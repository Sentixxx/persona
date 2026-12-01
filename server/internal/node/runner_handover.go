package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Runner handover across node processes (docs/operations/node-update.md "Runner adoption"). With
// PERSONA_NODE_RUNNER_HOST=1 a headless Claude conversation runs in a detached runner process. A resident node that
// execs into an update hands those runners to the next image instead of stopping them, and the next image adopts them:
//
//   - Every runner-hosted conversation this process owns has a handover record, refreshed at most once a second while it
//     changes (recordRunners): the runner's exact identity, the sequence this process applied, and the conversation's
//     process state. A node killed outright (a crash, the update watchdog rolling back an image that never confirmed)
//     therefore leaves records that a restarted image adopts, re-reading at most about a second of output.
//   - A hot update's exit (ArmRunnerHandover, then assistantKeeper.stopAll) stops reading each runner at an exact
//     applied cursor (runnerProcess.handOff) and writes the final record; nothing is stopped.
//   - A starting resident (AdoptOrReclaimRunners) keeps the runners whose record names a live runner, reclaims every
//     other name (noderunner.ReclaimAllExcept), and the first connection's Node re-dials each kept runner with its cursor,
//     listens on its gate socket again at the same path, restores its gate addresses and takes the conversation over
//     (installRunnerAdoptions) before it adopts the keeper's conversations.
//   - A hot update's transaction is bound to its runner inventory (update.json): runners_before, runners_reattached, and
//     node.update.confirm refused until the handover is complete (runnerHandoverConfirmable).
//
// With the switch off nothing here runs except the startup sweep, which reclaims every runner as before.

// runnerHandoverWithin bounds how long a hot exit waits for the line readers to finish the lines they hold.
var runnerHandoverWithin = 3 * time.Second

// runnerRecordEvery is how often a changed handover record is written.
var runnerRecordEvery = time.Second

// runnerAdoptWithin bounds re-dialing all adopted runners when the first connection's Node starts.
var runnerAdoptWithin = 15 * time.Second

func runnerHandoverDir(dataDir string) string {
	return filepath.Join(dataDir, "run", "runner-handover")
}

func runnerRecordPath(dataDir, conv string) string {
	return filepath.Join(runnerHandoverDir(dataDir), conv+".json")
}

// runnerRecord is what one node process leaves the next about one runner-hosted conversation. It holds no message
// text except the answer being generated (partial, sent to the hub again on adoption) and no credentials: gate leases
// are keys of local proxy addresses the CLI already holds in its environment.
type runnerRecord struct {
	Conv        string `json:"conv"`
	RunnerPID   int    `json:"runner_pid"`
	RunnerStart string `json:"runner_start"`
	// LastSeq is the last runner sequence the recording process applied; the next one replays from after it.
	LastSeq        uint64            `json:"last_seq"`
	Launcher       string            `json:"launcher"`
	Cwd            string            `json:"cwd"`
	Born           time.Time         `json:"born"`
	LastActive     time.Time         `json:"last_active"`
	Mode           string            `json:"mode,omitempty"`
	Effort         string            `json:"effort,omitempty"`
	Model          modelExecution    `json:"model"`
	Fingerprint    string            `json:"fingerprint,omitempty"`
	ProcKey        string            `json:"proc_key,omitempty"`
	Instructions   string            `json:"instructions,omitempty"`
	CanBypass      bool              `json:"can_bypass,omitempty"`
	Busy           bool              `json:"busy,omitempty"`
	FinalMessage   bool              `json:"final_message,omitempty"`
	Context        int               `json:"context,omitempty"`
	CompactIdleAt  int               `json:"compact_idle_at,omitempty"`
	DeclaredWindow int               `json:"declared_window,omitempty"`
	Tasks          []string          `json:"tasks,omitempty"`
	TasksObserved  bool              `json:"tasks_observed,omitempty"`
	PersonaMCPOnly bool              `json:"persona_mcp_only,omitempty"`
	Categories     string            `json:"categories,omitempty"`
	CategoriesSet  bool              `json:"categories_known,omitempty"`
	Guest          bool              `json:"guest,omitempty"`
	Origin         string            `json:"origin,omitempty"`
	Endpoint       string            `json:"endpoint,omitempty"`
	ClaudeVersion  string            `json:"claude_version,omitempty"`
	ReplyModel     string            `json:"reply_model,omitempty"`
	Partial        string            `json:"partial,omitempty"`
	InitSeen       bool              `json:"init_seen,omitempty"`
	Lifecycle      bool              `json:"lifecycle,omitempty"`
	TUI            bool              `json:"tui,omitempty"`
	CacheBase      string            `json:"cache_base,omitempty"`
	Gate           bool              `json:"gate,omitempty"`
	Leases         []runnerGateLease `json:"leases,omitempty"`
}

// runnerRecords serializes record writes and removals in this process, and remembers what was last written.
var runnerRecords = struct {
	sync.Mutex
	written map[string][]byte // conv -> bytes last written
}{written: map[string][]byte{}}

// writeRunnerRecord writes rec unless it is what was written last, or still (when given) says it no longer holds.
func writeRunnerRecord(dataDir string, rec runnerRecord, still func() bool) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	runnerRecords.Lock()
	defer runnerRecords.Unlock()
	if still != nil && !still() {
		return nil
	}
	if string(runnerRecords.written[rec.Conv]) == string(data) {
		return nil
	}
	if err := writePrivateFile(runnerRecordPath(dataDir, rec.Conv), data); err != nil {
		return err
	}
	runnerRecords.written[rec.Conv] = data
	return nil
}

// retireRunnerRecord removes conv's record: its runner ended in this process.
func retireRunnerRecord(dataDir, conv string) {
	runnerRecords.Lock()
	defer runnerRecords.Unlock()
	delete(runnerRecords.written, conv)
	_ = os.Remove(runnerRecordPath(dataDir, conv))
}

// writePrivateFile replaces path atomically with data, readable by this account only.
func writePrivateFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}

// handoverCapable: a runner-hosted Claude conversation whose CLI still runs and whose runner this process still reads.
// Only these are handed over; every other process (Codex, external adapters, direct spawning, a CLI that ended) keeps
// the existing behavior.
func (p *assistantProc) handoverCapable() bool {
	r := p.runner
	if r == nil || p.agent != "claude" || r.client == nil || r.handedOff.Load() || r.childFinished() || p.stopped.Load() || !p.attributable() {
		return false
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// registered: p is a conversation of its owner or of the resident's keeper, not a warm spare or a retired attempt.
func (p *assistantProc) registered() bool {
	o := p.owner.Load()
	if o == nil {
		return false
	}
	o.mu.Lock()
	in := o.procs[p.id] == p
	o.mu.Unlock()
	if in || o.keeper == nil {
		return in
	}
	o.keeper.mu.Lock()
	defer o.keeper.mu.Unlock()
	return o.keeper.procs[p.id] == p
}

// runnerHandoverPossible: this process hands runner-hosted conversations over on a hot exit.
func runnerHandoverPossible() bool { return runnerHostingEnabled() }

// snapshot is p's record now, with cursor as its applied sequence.
func (p *assistantProc) snapshot(cursor uint64, gp *gateProxy) runnerRecord {
	r := p.runner
	rec := runnerRecord{Conv: p.id, RunnerPID: r.meta.PID, RunnerStart: r.meta.StartTime, LastSeq: cursor, Launcher: p.launcher, Cwd: p.cwd,
		Born: p.born.UTC(), PersonaMCPOnly: p.personaMCPOnly, Categories: p.categories.value, CategoriesSet: p.categories.known, Guest: p.guest,
		Origin: p.origin, Endpoint: p.endpoint, TUI: p.tui, CacheBase: r.ends.CacheBase, Gate: r.ends.GateBase != ""}
	p.mu.Lock()
	rec.LastActive = p.lastActive.UTC()
	rec.Mode, rec.Effort, rec.Model, rec.Fingerprint, rec.ProcKey = p.mode, p.effort, p.model, p.fingerprint, p.procKey
	rec.Instructions, rec.CanBypass, rec.Busy, rec.FinalMessage = p.instructions, p.canBypass, p.busy, p.finalMessage
	rec.Context, rec.CompactIdleAt, rec.DeclaredWindow = p.context, p.compactIdleAt, p.declaredWindow
	rec.Tasks, rec.TasksObserved = slices.Clone(p.tasks), p.tasksObserved
	rec.ClaudeVersion, rec.ReplyModel, rec.Partial = p.claudeVersion, p.replyModel, p.partial.String()
	rec.InitSeen, rec.Lifecycle = p.initSeen, p.lifecycle
	p.mu.Unlock()
	rec.Model.StartupContext = nil
	if gp != nil && rec.Gate {
		rec.Leases = gp.leasesOf(p.id)
	}
	return rec
}

// recordRunners keeps the handover records of this process's runner-hosted conversations current until ctx ends. The
// resident runs it beside its connections (AttachWithTransport); without the switch it records nothing.
func recordRunners(ctx context.Context, keeper *assistantKeeper) {
	tick := time.NewTicker(runnerRecordEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if runnerHandoverPossible() {
			recordRunnersOnce(keeper)
		}
	}
}

func recordRunnersOnce(keeper *assistantKeeper) {
	liveAssistants.Range(func(k, _ any) bool {
		p := k.(*assistantProc)
		if !p.handoverCapable() || !p.registered() {
			return true
		}
		o := p.owner.Load()
		var gp *gateProxy
		if keeper != nil {
			keeper.mu.Lock()
			gp = keeper.gp
			keeper.mu.Unlock()
		}
		rec := p.snapshot(p.runner.appliedCursor(), gp)
		// Handed over or ended meanwhile: the final word is not this one's.
		if err := writeRunnerRecord(o.dir, rec, p.handoverCapable); err != nil {
			o.logf("runner conv=%s: handover record: %v", short(p.id), err)
		}
		return true
	})
}

// The resident's handover state for this process: armed by the nodecmd worker right before a hot exit, the data
// directory set at startup, the update transaction a starting image adopted under, and what is waiting for the first
// connection's Node.
var runnerHandover = struct {
	sync.Mutex
	dataDir   string
	armed     bool
	armedID   string
	tx        *runnerTx // the committed update this image reports handover counts for (nil: none)
	adoptions []runnerAdoption
	adopting  bool // records were found and the first Node has not taken them over yet
}{}

// runnerTx is a hot update's transaction bound to its runner inventory (update.json). Runners holds every conversation
// the old image counted (at commit, and any it handed over later); Outcomes says what became of each at its exit:
// "handed_over", "finished" (its CLI ended before the exit: accounted for) or "stopped" (it was cut). Adopted is
// filled in by the new image.
type runnerTx struct {
	ID       string            `json:"id"`
	Target   string            `json:"target"`
	From     string            `json:"from,omitempty"`
	Runners  []string          `json:"runners"`
	Outcomes map[string]string `json:"outcomes,omitempty"`
	Exited   bool              `json:"exited,omitempty"`
	adopted  map[string]bool
	done     bool
}

func runnerTxPath(dataDir string) string {
	return filepath.Join(runnerHandoverDir(dataDir), "update.json")
}

func readRunnerTx(dataDir string) (*runnerTx, error) {
	b, err := os.ReadFile(runnerTxPath(dataDir))
	if err != nil {
		return nil, err
	}
	var tx runnerTx
	if err := json.Unmarshal(b, &tx); err != nil {
		return nil, err
	}
	return &tx, nil
}

func writeRunnerTx(dataDir string, tx *runnerTx) error {
	b, err := json.Marshal(tx)
	if err != nil {
		return err
	}
	return writePrivateFile(runnerTxPath(dataDir), b)
}

// handoverInventory is every registered, handover-capable conversation this process runs now, sorted.
func handoverInventory() []string {
	var out []string
	liveAssistants.Range(func(k, _ any) bool {
		if p := k.(*assistantProc); p.handoverCapable() && p.registered() {
			out = append(out, p.id)
		}
		return true
	})
	slices.Sort(out)
	return slices.Compact(out)
}

// recordHotCommit binds the committed update id (target version, from version) to the runner inventory at commit.
func recordHotCommit(dataDir, id, target, from string) error {
	if id == "" {
		return errors.New("runner handover: no update id")
	}
	return writeRunnerTx(dataDir, &runnerTx{ID: id, Target: target, From: from, Runners: handoverInventory()})
}

// ArmRunnerHandover makes the resident's coming exit a hot one: the keeper hands runner-hosted conversations to the
// next image instead of stopping them. updateID is the committed update ("" for a deployment restart). Nothing happens
// with runner hosting off.
func ArmRunnerHandover(updateID string) {
	if !runnerHandoverPossible() {
		return
	}
	runnerHandover.Lock()
	runnerHandover.armed, runnerHandover.armedID = true, updateID
	runnerHandover.Unlock()
}

func runnerHandoverArmed() (bool, string, string) {
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	return runnerHandover.armed, runnerHandover.armedID, runnerHandover.dataDir
}

// handOffRunners hands every handover-capable conversation of procs to the next node process and returns the others,
// for the caller to stop as before. It runs at a hot exit only (stopAll), after the last connection ended.
func (k *assistantKeeper) handOffRunners(procs []*assistantProc) []*assistantProc {
	armed, updateID, dataDir := runnerHandoverArmed()
	if !armed {
		return procs
	}
	var gp *gateProxy
	k.mu.Lock()
	gp = k.gp
	k.mu.Unlock()
	var rest []*assistantProc
	outcomes := map[string]string{}
	type handed struct {
		p      *assistantProc
		cursor uint64
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var list []handed
	for _, p := range procs {
		if !p.handoverCapable() {
			if p.runner != nil {
				if p.runner.childFinished() {
					outcomes[p.id] = "finished"
				} else {
					outcomes[p.id] = "stopped"
				}
			}
			rest = append(rest, p)
			continue
		}
		wg.Add(1)
		go func(p *assistantProc) {
			defer wg.Done()
			cursor, ok := p.runner.handOff(runnerHandoverWithin)
			mu.Lock()
			defer mu.Unlock()
			if !ok {
				outcomes[p.id] = "stopped"
				rest = append(rest, p)
				return
			}
			list = append(list, handed{p, cursor})
		}(p)
	}
	wg.Wait()
	for _, h := range list {
		dir := dataDir
		if o := h.p.owner.Load(); o != nil && o.dir != "" {
			dir = o.dir
		}
		dataDir = dir
		rec := h.p.snapshot(h.cursor, gp)
		runnerRecords.Lock()
		delete(runnerRecords.written, rec.Conv) // the final word, written whatever was written before
		runnerRecords.Unlock()
		if err := writeRunnerRecord(dir, rec, nil); err != nil {
			log.Printf("node: runner conv=%s: handover record: %v (it will be reclaimed)", short(h.p.id), err)
			outcomes[h.p.id] = "stopped"
			continue
		}
		outcomes[h.p.id] = "handed_over"
		liveAssistants.Delete(h.p) // nothing of this process speaks for it any more
		log.Printf("node: runner conv=%s: handed over at seq %d", short(h.p.id), h.cursor)
	}
	if updateID != "" && dataDir != "" {
		tx, err := readRunnerTx(dataDir)
		if err != nil || tx.ID != updateID {
			tx = &runnerTx{ID: updateID}
		}
		if tx.Outcomes == nil {
			tx.Outcomes = map[string]string{}
		}
		for conv, outcome := range outcomes {
			if !slices.Contains(tx.Runners, conv) {
				if outcome != "handed_over" {
					continue // never counted: a conversation that ended after commit without being handed over
				}
				tx.Runners = append(tx.Runners, conv)
			}
			tx.Outcomes[conv] = outcome
		}
		for _, conv := range tx.Runners {
			if _, ok := tx.Outcomes[conv]; !ok {
				tx.Outcomes[conv] = "finished" // counted at commit, ended before the exit
			}
		}
		slices.Sort(tx.Runners)
		tx.Exited = true
		if err := writeRunnerTx(dataDir, tx); err != nil {
			log.Printf("node: runner handover transaction: %v", err)
		}
	}
	return rest
}

// runnerAdoption is one record a starting image found with its runner still live, waiting for the first Node.
type runnerAdoption struct {
	rec  runnerRecord
	meta runnerproto.Metadata
}

// AdoptOrReclaimRunners runs once when a resident node starts, before it serves anything and while it owns no runner
// (nodecmd runResident). With runner hosting on, every handover record whose runner still runs is kept for the first
// connection's Node to adopt; everything else under the runner directory is reclaimed as before (#19899), records
// naming dead runners are removed. With the switch off every runner is reclaimed and every record dropped. version is
// this image's: a hot update's transaction is reported only by the image it targeted.
func AdoptOrReclaimRunners(ctx context.Context, version string, logf func(string, ...any)) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	adoptOrReclaimRunnersIn(ctx, identity.DataDir(home), version, logf)
}

func adoptOrReclaimRunnersIn(ctx context.Context, dataDir, version string, logf func(string, ...any)) {
	ctx, cancel := context.WithTimeout(ctx, reclaimRunnersWait)
	defer cancel()
	runnerHandover.Lock()
	runnerHandover.dataDir = dataDir
	runnerHandover.armed, runnerHandover.armedID = false, ""
	runnerHandover.adoptions, runnerHandover.adopting, runnerHandover.tx = nil, false, nil
	runnerHandover.Unlock()
	keep := map[string]bool{}
	var adoptions []runnerAdoption
	entries, _ := os.ReadDir(runnerHandoverDir(dataDir))
	for _, e := range entries {
		conv, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.Name() == "update.json" || strings.HasPrefix(e.Name(), ".") {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				_ = os.Remove(filepath.Join(runnerHandoverDir(dataDir), e.Name()))
			}
			continue
		}
		path := runnerRecordPath(dataDir, conv)
		var rec runnerRecord
		b, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(b, &rec)
		}
		if err == nil && rec.Conv != conv {
			err = errors.New("record names another conversation")
		}
		if err != nil {
			logf("runner conv=%s: unreadable handover record dropped: %v", short(conv), err)
			_ = os.Remove(path)
			continue
		}
		if !runnerHostingEnabled() {
			_ = os.Remove(path)
			continue
		}
		meta, err := noderunner.Locate(ctx, dataDir, conv, rec.RunnerPID, rec.RunnerStart)
		if err != nil {
			logf("runner conv=%s: handover record names no live runner (%v): reclaimed", short(conv), err)
			_ = os.Remove(path)
			continue
		}
		keep[conv] = true
		adoptions = append(adoptions, runnerAdoption{rec: rec, meta: meta})
	}
	found, err := noderunner.ReclaimAllExcept(ctx, dataDir, keep)
	for conv, r := range found {
		logf("runner conv=%s: reclaimed at startup (%s)", short(conv), r)
	}
	if err != nil {
		logf("runner reclaim at startup: %v", err)
	}
	var tx *runnerTx
	if t, err := readRunnerTx(dataDir); err == nil {
		if runnerHostingEnabled() && t.Target == version && version != "" {
			tx = t
			tx.adopted = map[string]bool{}
		} else {
			_ = os.Remove(runnerTxPath(dataDir)) // rolled back, or an update for another version: nothing to report
		}
	}
	runnerHandover.Lock()
	runnerHandover.adoptions = adoptions
	runnerHandover.adopting = len(adoptions) > 0
	runnerHandover.tx = tx
	if tx != nil && len(adoptions) == 0 {
		tx.done = true
	}
	runnerHandover.Unlock()
	if len(adoptions) > 0 {
		logf("runner handover: %d conversation(s) to take over", len(adoptions))
	}
}

// installRunnerAdoptions takes over, for n, the runners the starting image kept, once: each is re-dialed at its
// recorded cursor, its gate socket listened on again and its addresses restored, and its conversation put in the
// keeper for keeper.adopt. A runner that cannot be re-dialed is reclaimed. Only a resident Node calls it, at the start
// of Serve.
func (n *Node) installRunnerAdoptions() {
	runnerHandover.Lock()
	list := runnerHandover.adoptions
	runnerHandover.adoptions = nil
	pending := runnerHandover.adopting
	runnerHandover.Unlock()
	if !pending {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), runnerAdoptWithin)
	defer cancel()
	adopted := map[string]bool{}
	for _, a := range list {
		p, err := n.adoptRunner(ctx, a)
		if err != nil {
			n.logf("runner conv=%s: take over failed (%v): reclaimed", short(a.rec.Conv), err)
			retireRunnerRecord(n.dir, a.rec.Conv)
			if r, rerr := noderunner.Reclaim(ctx, n.dir, a.rec.Conv); rerr != nil {
				n.logf("runner conv=%s: reclaim after a failed take over: %v (%s)", short(a.rec.Conv), rerr, r)
			}
			continue
		}
		adopted[a.rec.Conv] = true
		n.keeper.mu.Lock()
		n.keeper.procs[p.id] = p
		n.keeper.mu.Unlock()
		n.logf("runner conv=%s: taken over at seq %d", short(p.id), a.rec.LastSeq)
	}
	runnerHandover.Lock()
	if tx := runnerHandover.tx; tx != nil {
		for conv := range adopted {
			tx.adopted[conv] = true
		}
		tx.done = true
	}
	runnerHandover.adopting = false
	runnerHandover.Unlock()
}

// adoptRunner re-dials one kept runner and rebuilds its conversation's process in n.
func (n *Node) adoptRunner(ctx context.Context, a runnerAdoption) (*assistantProc, error) {
	rec := a.rec
	id := rec.Conv
	if _, taken := ownedRunners.LoadOrStore(id, struct{}{}); taken {
		return nil, errors.New("runner conversation already owned")
	}
	release := func() { ownedRunners.Delete(id) }
	cleanup := release
	releaseGates := func() {}
	if rec.Gate {
		if err := noderunner.ReleaseGate(ctx, n.dir, id); err != nil {
			release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		_, closeGate, err := n.runnerGateSocket(id)
		if err != nil {
			release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		cleanup = func() { closeGate(); release() }
		if len(rec.Leases) > 0 {
			if releaseGates, err = n.gates().restoreLeases(id, rec.Leases); err != nil {
				cleanup()
				return nil, fmt.Errorf("gate addresses: %w", err)
			}
		}
	}
	client, meta, err := noderunner.Adopt(ctx, n.dir, id, rec.RunnerPID, rec.RunnerStart, rec.LastSeq)
	if err != nil {
		releaseGates()
		cleanup()
		return nil, err
	}
	dataDir := n.dir
	runner := &runnerProcess{cleanup: cleanup, ends: runnerproto.Endpoints{CacheBase: rec.CacheBase}, retire: func() { retireRunnerRecord(dataDir, id) }}
	if rec.Gate {
		runner.ends.GateBase = "adopted" // the forwarder lives in the runner; only "has a gate" matters here
	}
	runner.attach(client, meta, rec.LastSeq)
	cmd := &exec.Cmd{Dir: rec.Cwd}
	cmd.Process, _ = os.FindProcess(meta.ChildPID)
	var cacheProxy assistantCacheProxy
	if rec.CacheBase != "" {
		cacheProxy = &runnerCache{process: runner, base: rec.CacheBase}
	}
	p := &assistantProc{runner: runner, cacheProxy: cacheProxy, id: id, agent: "claude", launcher: rec.Launcher, cwd: rec.Cwd, cmd: cmd, stdin: runner,
		exited: make(chan struct{}), ready: make(chan struct{}), stderrDone: make(chan struct{}), born: rec.Born, lastActive: rec.LastActive,
		mode: rec.Mode, effort: rec.Effort, canBypass: rec.CanBypass, model: rec.Model, fingerprint: rec.Fingerprint, procKey: rec.ProcKey,
		instructions: rec.Instructions, personaMCPOnly: rec.PersonaMCPOnly, categories: sessionCategoriesState{value: rec.Categories, known: rec.CategoriesSet},
		guest: rec.Guest, origin: rec.Origin, compactIdleAt: rec.CompactIdleAt, declaredWindow: rec.DeclaredWindow, endpoint: rec.Endpoint, tui: rec.TUI,
		busy: rec.Busy, finalMessage: rec.FinalMessage, context: rec.Context, tasks: slices.Clone(rec.Tasks), tasksObserved: rec.TasksObserved,
		claudeVersion: rec.ClaudeVersion, replyModel: rec.ReplyModel, initSeen: rec.InitSeen, lifecycle: rec.Lifecycle,
		pidStart: meta.ChildStartTime}
	if p.born.IsZero() {
		p.born = time.Now()
	}
	p.partial.WriteString(rec.Partial)
	p.started() // its CLI started long ago, in the earlier process
	p.owner.Store(n)
	liveAssistants.Store(p, struct{}{})
	if cacheProxy != nil {
		n.cacheWarmPool().put(id, cacheProxy, rec.Launcher, rec.Model, n.executionFingerprint(rec.Launcher, modelExecution{}))
	}
	go watchAssistantStderr(log.New(io.Discard, "", 0), p, runner.stderr)
	go n.readAssistant(p, runner.stdout)
	go n.watchClaudeExit(p, cmd, cacheProxy, func() {}, func() {}, releaseGates)
	return p, nil
}

// runnerInventory is node.info's runners: every runner-hosted conversation this process reads, for a node that
// announces node_runner_v1 (nil otherwise).
func (n *Node) runnerInventory() []proto.NodeRunner {
	if !n.announcesRunners() {
		return nil
	}
	out := []proto.NodeRunner{}
	liveAssistants.Range(func(k, _ any) bool {
		p := k.(*assistantProc)
		if p.handoverCapable() && p.registered() {
			out = append(out, proto.NodeRunner{Session: p.id, RunnerVersion: p.runner.meta.BinaryVersion, Protocol: 1, Since: p.born.UTC()})
		}
		return true
	})
	slices.SortFunc(out, func(a, b proto.NodeRunner) int { return strings.Compare(a.Session, b.Session) })
	return out
}

// runnerCounts is node.info's runners_before and runners_reattached for the hot update this image adopted under:
// both nil without one (or without the capability), explicit zeroes for an empty inventory.
func (n *Node) runnerCounts() (before, reattached *int) {
	if !n.announcesHotUpdate() {
		return nil, nil
	}
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	tx := runnerHandover.tx
	if tx == nil {
		return nil, nil
	}
	b, r := tx.counts()
	return &b, &r
}

// counts: every runner the transaction counted, and the ones accounted for: taken over by this image, or finished
// before the exit.
func (tx *runnerTx) counts() (before, reattached int) {
	for _, conv := range tx.Runners {
		before++
		switch tx.Outcomes[conv] {
		case "finished":
			reattached++
		case "handed_over":
			if tx.adopted[conv] {
				reattached++
			}
		}
	}
	return before, reattached
}

// errRunnerHandoverIncomplete refuses node.update.confirm while the update's runners are not all accounted for: the
// hub must not confirm an image that cut a conversation, and the watchdog then restores the previous one.
var errRunnerHandoverIncomplete = errors.New("runner handover is not complete: confirmation refused")

// runnerHandoverConfirmable says whether node.update.confirm may go on for version.
func runnerHandoverConfirmable(version string) error {
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	tx := runnerHandover.tx
	if tx == nil || tx.Target != version {
		return nil
	}
	if !tx.done || runnerHandover.adopting {
		return errRunnerHandoverIncomplete
	}
	if !tx.Exited && len(tx.Runners) > 0 {
		return errRunnerHandoverIncomplete // the old image never said what became of them
	}
	if before, reattached := tx.counts(); before != reattached {
		return errRunnerHandoverIncomplete
	}
	return nil
}

// runnerHandoverConfirmed drops the transaction once the update is confirmed: its counts are no longer needed.
func runnerHandoverConfirmed(version string) {
	runnerHandover.Lock()
	defer runnerHandover.Unlock()
	if tx := runnerHandover.tx; tx != nil && tx.Target == version {
		runnerHandover.tx = nil
		if runnerHandover.dataDir != "" {
			_ = os.Remove(runnerTxPath(runnerHandover.dataDir))
		}
	}
}

// announcesRunners: a resident node with runner hosting on hosts headless Claude conversations in runners and reports
// them (node_runner_v1).
func (n *Node) announcesRunners() bool { return n.keeper != nil && runnerHostingEnabled() }

// announcesHotUpdate: such a node that can take updates and hands its runners over at the exec (node_hot_update_v1).
// Only where the update execs in place: a supervisor restart (Windows) is not verified to keep runners alive.
func (n *Node) announcesHotUpdate() bool {
	if !n.announcesRunners() || !ResidentHandoverSupported || n.updater == nil {
		return false
	}
	ok, _ := n.updater.Capability()
	return ok
}
