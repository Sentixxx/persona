package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// ownedRunners holds the conversations whose runner this node process launched and has not finished with: from
// prepareRunnerProcess until the runner's cleanup (its gate socket closed). Reclaim never touches one of these.
var ownedRunners sync.Map // conversation id -> struct{}

// runner_host remains opt-in and local to the node; it advertises no capability.
func runnerHostingEnabled() bool {
	// Local opt-in binding of node.runner_host. No hub/protocol setting is added.
	config := runnerproto.Config{RunnerHost: os.Getenv("PERSONA_NODE_RUNNER_HOST") == "1"}
	return config.RunnerHost
}

type assistantCacheProxy interface {
	BaseURL() string
	Input()
	Confirm(string)
	Forget()
	Close()
	CloseListener()
	Discarded() bool
	Tripped() bool
	Tick(context.Context, time.Time, *assistantwire.CacheKeepalive, bool)
}

// runnerProcess is the common stdio/wait/signal adapter for hosted runtimes.
// It has one event reader and never adopts an existing runner or replays a cursor.
type runnerProcess struct {
	prepared       *noderunner.Prepared
	client         *noderunner.Client
	childPID       int
	runnerPID      int
	stdout, stderr *io.PipeReader
	out, errout    *io.PipeWriter
	done           chan struct{}
	childDone      chan struct{}
	childOnce      sync.Once
	cacheDiscarded bool
	cacheTripped   bool
	onCacheTrip    func()
	mu             sync.Mutex
	err            error
	exitCode       int
	cleanup        func()
	cacheSeq       uint64
	cachePending   map[string]chan struct{}
}

func (r *runnerProcess) Write(b []byte) (int, error) {
	if err := r.client.Send(runnerproto.Request{Type: runnerproto.RequestInput, Data: b}); err != nil {
		return 0, err
	}
	return len(b), nil
}
func (r *runnerProcess) Close() error { return r.signal(false) }
func (r *runnerProcess) signal(force bool) error {
	signal := "term"
	if force {
		signal = "kill"
	}
	return r.client.Send(runnerproto.Request{Type: runnerproto.RequestSignal, Signal: signal})
}
func (r *runnerProcess) wait() error { <-r.childDone; r.mu.Lock(); defer r.mu.Unlock(); return r.err }
func (r *runnerProcess) start(ctx context.Context, child runnerproto.Child) error {
	c, meta, err := r.prepared.Launch(ctx, child)
	if err != nil {
		return err
	}
	r.client = c
	r.childPID = meta.ChildPID
	r.runnerPID = meta.PID
	r.stdout, r.out = io.Pipe()
	r.stderr, r.errout = io.Pipe()
	r.done = make(chan struct{})
	r.childDone = make(chan struct{})
	go func() {
		defer close(r.done)
		defer r.finishChild()
		defer r.prepared.Wait()
		defer c.Close()
		defer r.out.Close()
		defer r.errout.Close()
		defer r.cleanup()
		heartbeat := time.NewTicker(30 * time.Second)
		defer heartbeat.Stop()
		heartbeatDone := make(chan struct{})
		defer close(heartbeatDone)
		go func() {
			for {
				select {
				case <-heartbeat.C:
					_ = c.Send(runnerproto.Request{Type: runnerproto.RequestHeartbeat})
				case <-heartbeatDone:
					return
				}
			}
		}()
		for {
			event, err := c.Next()
			if err != nil {
				r.mu.Lock()
				if !r.childFinished() {
					r.err = err
				}
				r.mu.Unlock()
				return
			}
			switch event.Type {
			case runnerproto.EventCache:
				r.mu.Lock()
				ch := r.cachePending[event.Token]
				delete(r.cachePending, event.Token)
				r.cacheDiscarded = event.Discarded
				var onTrip func()
				if event.Tripped && !r.cacheTripped {
					r.cacheTripped = true
					onTrip = r.onCacheTrip
				}
				r.mu.Unlock()
				if ch != nil {
					close(ch)
				}
				if onTrip != nil {
					onTrip()
				}
			case runnerproto.EventOutput:
				w := r.out
				if event.Stream == "stderr" {
					w = r.errout
				}
				if _, err = w.Write(append(event.Data, '\n')); err != nil {
					_ = r.signal(true)
					return
				}
			case runnerproto.EventExit:
				r.mu.Lock()
				r.exitCode = event.ExitCode
				if event.Message != "" {
					r.err = errors.New("runner child ended")
				}
				r.mu.Unlock()
				if r.endpoints().CacheBase == "" {
					return
				}
				r.finishChild()
			// Keep reading cache acknowledgements after the CLI is released.
			case runnerproto.EventError:
				r.mu.Lock()
				r.err = errors.New("runner protocol failed")
				r.mu.Unlock()
				return
			}
		}
	}()
	return nil
}

type runnerCache struct {
	process *runnerProcess
	base    string
}

func (p *runnerCache) BaseURL() string { return p.base }
func (p *runnerCache) send(c runnerproto.CacheControl) {
	p.process.mu.Lock()
	client := p.process.client
	p.process.mu.Unlock()
	if client != nil {
		data, _ := json.Marshal(c)
		_ = client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Data: data})
	}
}
func (p *runnerCache) Input() { p.send(runnerproto.CacheControl{Action: "input"}) }
func (p *runnerCache) Confirm(id string) {
	p.send(runnerproto.CacheControl{Action: "confirm", Message: id})
}
func (p *runnerCache) Forget() {
	p.send(runnerproto.CacheControl{Action: "forget"})
}
func (p *runnerCache) Close() {
	if p.process.client == nil {
		return
	}
	p.send(runnerproto.CacheControl{Action: "close"})
	select {
	case <-p.process.done:
	case <-time.After(10 * time.Second):
	}
}
func (p *runnerCache) CloseListener() { p.send(runnerproto.CacheControl{Action: "close-listener"}) }
func (p *runnerCache) Discarded() bool {
	p.process.mu.Lock()
	defer p.process.mu.Unlock()
	select {
	case <-p.process.done:
		return true
	default:
	}
	return p.process.cacheDiscarded
}
func (p *runnerCache) Tripped() bool {
	p.process.mu.Lock()
	defer p.process.mu.Unlock()
	return p.process.cacheTripped
}
func (p *runnerCache) Tick(ctx context.Context, now time.Time, policy *assistantwire.CacheKeepalive, idle bool) {
	r := p.process
	r.mu.Lock()
	if r.client == nil {
		r.mu.Unlock()
		return
	}
	r.cacheSeq++
	token := strconv.FormatUint(r.cacheSeq, 10)
	ch := make(chan struct{})
	if r.cachePending == nil {
		r.cachePending = map[string]chan struct{}{}
	}
	r.cachePending[token] = ch
	r.mu.Unlock()
	defer func() { r.mu.Lock(); delete(r.cachePending, token); r.mu.Unlock() }()
	data, _ := json.Marshal(runnerproto.CacheControl{Action: "tick", Now: now, Policy: policy, Idle: idle})
	if r.client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Token: token, Data: data}) != nil {
		return
	}
	timer := time.NewTimer(2*time.Minute + 10*time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-r.done:
	case <-ctx.Done():
	case <-timer.C:
	}
}

// prepareRunnerProcess launches a detached runner process and exchanges its
// bootstrap resources before the runtime command is started. Both Claude
// headless sessions (PR-4) and future hosted runtimes (PR-5) share this entry.
func (n *Node) prepareRunnerProcess(parent context.Context, id string, resources runnerproto.Resources, withGate bool) (*runnerProcess, error) {
	// One launch per conversation in this process at a time; whatever a runner of another node process left for the
	// conversation is reclaimed first, or its names would fail this launch (noderunner/reclaim.go).
	if _, taken := ownedRunners.LoadOrStore(id, struct{}{}); taken {
		return nil, errors.New("runner conversation still running")
	}
	release := func() { ownedRunners.Delete(id) }
	if r, err := noderunner.Reclaim(parent, n.dir, id); err != nil {
		release()
		return nil, err
	} else if r != noderunner.ReclaimNone {
		n.logf("runner conv=%s: reclaimed what an earlier node left (%s)", short(id), r)
	}
	cleanup := release
	if withGate {
		socket, closeGate, err := n.runnerGateSocket(id)
		if err != nil {
			release()
			return nil, err
		}
		resources.GateSocket = socket
		cleanup = func() { closeGate(); release() }
	}
	binary, err := os.Executable()
	if err != nil {
		cleanup()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	prepared, err := noderunner.Prepare(ctx, binary, n.dir, filepath.Join(n.dir, "logs"), id, resources)
	if err != nil {
		cleanup()
		return nil, err
	}
	return &runnerProcess{prepared: prepared, cleanup: cleanup}, nil
}

// endpoints returns the local cache/gate addresses announced during bootstrap.
func (r *runnerProcess) endpoints() runnerproto.Endpoints {
	return r.prepared.Endpoints()
}

// abort tears down an unstarted runner preparation and its gate listener.
func (r *runnerProcess) abort() {
	if r.client != nil {
		return
	}
	_ = r.prepared.Close()
	r.cleanup()
}

// exitStatus returns the hosted child's exit code after wait returns.
func (r *runnerProcess) exitStatus() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.exitCode
}

func (n *Node) prepareClaudeRunner(parent context.Context, id, launcher, cwd, settings, configPath string, c assistantCompaction, e modelExecution, excluded bool) (*runnerProcess, assistantCacheProxy, string, string, error) {
	if err := n.retireHostedCache(parent, id); err != nil {
		return nil, nil, "", "", err
	}
	resources, route, stamp, cacheOK := n.cacheWarmResources(id, launcher, cwd, settings, configPath, c, e, excluded)
	process, err := n.prepareRunnerProcess(parent, id, resources, true)
	if err != nil {
		return nil, nil, "", "", err
	}
	if !cacheOK || process.endpoints().CacheBase == "" {
		return process, nil, "", "", nil
	}
	b := n.cacheWarmPool()
	process.onCacheTrip = func() {
		if b.tripCacheWarm(route, stamp) {
			n.logf("cache_proxy launcher=%s circuit=tripped cooldown=%s", launcher, cacheWarmCooldown)
		}
	}
	upper, lower := addNoProxy(cacheProxyLoopbackNoProxy, func(k string) string { return resources.ProxyEnv[k] })
	return process, &runnerCache{process: process, base: process.endpoints().CacheBase}, upper, lower, nil
}

// Only local gate proxy bases are changed; credentials never enter runner resources.
func runnerGateEnv(env []string, base string, local string) []string {
	out := append([]string(nil), env...)
	for i, entry := range out {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		u, err := url.Parse(v)
		if err == nil && u.Scheme == "http" && u.Host == local {
			out[i] = k + "=" + base + u.RequestURI()
		}
	}
	return out
}

func (r *runnerProcess) childFinished() bool {
	select {
	case <-r.childDone:
		return true
	default:
		return false
	}
}
func (r *runnerProcess) finishChild() {
	r.childOnce.Do(func() { _ = r.out.Close(); _ = r.errout.Close(); close(r.childDone) })
}

func (n *Node) retireHostedCache(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pool := n.cacheWarmPool()
	pool.mu.Lock()
	entry := pool.entries[id]
	pool.mu.Unlock()
	if entry == nil {
		return nil
	}
	cache, ok := entry.proxy.(*runnerCache)
	if !ok {
		return nil
	}
	if !cache.process.childFinished() {
		return errors.New("runner conversation still running")
	}
	cache.send(runnerproto.CacheControl{Action: "close"})
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-cache.process.done:
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("runner cache retirement timed out")
	}
	pool.mu.Lock()
	if pool.entries[id] == entry {
		delete(pool.entries, id)
	}
	pool.mu.Unlock()
	return nil
}

// reclaimRunnersWait bounds the resident node's startup sweep of runners: each one is given noderunner's own stop
// window, in parallel, and the sweep never holds up serving for longer than this.
var reclaimRunnersWait = 15 * time.Second

// ReclaimOrphanRunners stops the runners an earlier node process left and removes their names, once, when a resident
// node starts and before it serves anything, so it owns no runner yet. Nothing adopts a runner across node processes
// yet: an earlier node that ended cleanly stopped its own (assistantKeeper.stopAll), and one that crashed, was killed,
// or was rolled back by the update recovery process left them with nobody reading their output. They would hold their
// CLIs and conversations forever, since the orphan hook stops only runners marked idle. Runs whether or not runner
// hosting is on now, so switching it off and restarting the node also clears what it left.
// Only the resident entry point (nodecmd runResident) calls it, after it holds the resident lock.
func ReclaimOrphanRunners(ctx context.Context, logf func(string, ...any)) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	reclaimOrphanRunnersIn(ctx, identity.DataDir(home), logf)
}

func reclaimOrphanRunnersIn(ctx context.Context, dataDir string, logf func(string, ...any)) {
	ctx, cancel := context.WithTimeout(ctx, reclaimRunnersWait)
	defer cancel()
	found, err := noderunner.ReclaimAll(ctx, dataDir)
	for conv, r := range found {
		logf("runner conv=%s: reclaimed at startup (%s)", short(conv), r)
	}
	if err != nil {
		logf("runner reclaim at startup: %v", err)
	}
}
