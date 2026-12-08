//go:build orcaiso

package node

// Live write tests against an isolated Orca runtime (#17058), Linux only:
//
//	PERSONA_ORCA_ISO_SERVER=<Orca server install> go test -tags orcaiso -run OrcaIsolated ./internal/node/ -v
//
// PERSONA_ORCA_ISO_SERVER is an Orca server install: the directory holding orcad/orcad-server.js and
// runtimes/node-*/bin/node (Orca 1.4.277 and 1.4.284 checked). Each test starts its own headless Orca server with a
// temporary HOME, profile and loopback port, and drives Persona's own Orca host and client against it: a terminal opened
// for a start, a program started in it, text typed and keys pressed, the terminal closed; a pane split and the new one
// closed, a tab renamed, a tab closed whole, the worktree renamed; a worktree made and removed; a folder project's
// made with Git and removed (#13363); a worktree pinned and unpinned (#19323); an agy in a terminal
// found with its conversation and a message for that conversation sent to it (when agy is installed); a terminal fitted
// to a phone's size and given back, and taken back at the computer (#19324). Nothing reaches
// the user's Orca or agy: the client is pinned to the temporary runtime's metadata, nothing is written unless that
// metadata, the runtime that answers and the process it names are the temporary ones, the process scan keeps only
// processes with the temporary HOME (agy's data directory is under it), and at the end only processes with that HOME
// are stopped, each by PID after checking its environment, never by name. docs/operations/testing.md, "Isolated Orca
// runtime (#17058)".

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// orcaIso is one isolated Orca server: its temporary root (HOME is root/home), the metadata the client is pinned to,
// the process the test started, Persona's client and host on it, and a throwaway repository Orca holds as a worktree.
type orcaIso struct {
	root, home, meta string
	cmd              *exec.Cmd
	exited           chan struct{} // closed once the server this test started has exited
	c                *orcart.Client
	h                *orcaHost
	repo, space      string // the repository and its worktree id
}

// startOrcaIso starts the Orca server PERSONA_ORCA_ISO_SERVER names with a fresh HOME, profile and port, waits until
// it is ready, checks it is the temporary one, and registers a throwaway repository (repo.add). Without the variable,
// or off Linux, the test is skipped.
func startOrcaIso(t *testing.T) *orcaIso {
	t.Helper()
	server := os.Getenv("PERSONA_ORCA_ISO_SERVER")
	if server == "" {
		t.Skip("PERSONA_ORCA_ISO_SERVER is not set: the Orca server install to run in isolation")
	}
	if runtime.GOOS != "linux" {
		t.Skip("the isolation checks read /proc")
	}
	nodes, _ := filepath.Glob(filepath.Join(server, "runtimes", "node-*", "bin", "node"))
	script := filepath.Join(server, "orcad", "orcad-server.js")
	if len(nodes) != 1 {
		t.Fatalf("PERSONA_ORCA_ISO_SERVER: want one runtimes/node-*/bin/node, found %d", len(nodes))
	}
	if _, err := os.Stat(script); err != nil {
		t.Fatalf("PERSONA_ORCA_ISO_SERVER: %v", err)
	}
	// A short root: the server's unix socket lives under it and its path must fit in sun_path.
	root, err := os.MkdirTemp("", "orca-iso-")
	if err != nil {
		t.Fatal(err)
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	o := &orcaIso{root: root, home: filepath.Join(root, "home")}
	o.meta = filepath.Join(o.home, ".local", "share", "Orca", "orca-runtime.json")
	t.Cleanup(func() { o.stop(t) })
	for _, d := range []string{filepath.Join(o.home, ".config"), filepath.Join(o.home, ".local", "share"), filepath.Join(o.home, ".local", "state")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	logFile, err := os.Create(filepath.Join(root, "serve.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	o.cmd = exec.Command(nodes[0], script, "--bind", "127.0.0.1", "--port", strconv.Itoa(freeLoopbackPort(t)), "--no-pairing", "--refuse-public")
	o.cmd.Dir = o.home
	// An environment of its own: no ORCA_* variable of the user's Orca, no HOME or XDG directory of theirs.
	o.cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + o.home, "USER=" + os.Getenv("USER"), "LANG=C.UTF-8", "SHELL=/bin/bash",
		"XDG_CONFIG_HOME=" + filepath.Join(o.home, ".config"), "XDG_DATA_HOME=" + filepath.Join(o.home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(o.home, ".local", "state"), "ORCA_USER_DATA_PATH=" + filepath.Join(o.home, ".config", "orca"),
		"GIT_CONFIG_NOSYSTEM=1"}
	o.cmd.Stdout, o.cmd.Stderr = logFile, logFile
	if err := o.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	o.exited = make(chan struct{})
	go func() { _ = o.cmd.Wait(); close(o.exited) }()
	waitWithin(t, 90*time.Second, "the isolated Orca server ready", func() bool {
		b, _ := os.ReadFile(filepath.Join(root, "serve.log"))
		_, err := os.Stat(o.meta)
		return bytes.Contains(b, []byte("Orca server ready")) && err == nil
	})
	// Anything in the test process that looks Orca up by ORCA_USER_DATA_PATH (TestMain points it at nothing) finds the
	// temporary runtime.
	t.Setenv("ORCA_USER_DATA_PATH", filepath.Dir(o.meta))
	o.c = &orcart.Client{MetaPath: o.meta, Log: t.Logf}
	o.h = newOrcaHost(o.c)
	o.h.scan = o.scan
	o.guard(t)

	o.repo = filepath.Join(root, "proj")
	o.git(t, root, "init", "-q", "-b", "main", o.repo)
	if err := os.WriteFile(filepath.Join(o.repo, "README.md"), []byte("isolated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.git(t, o.repo, "add", "README.md")
	o.git(t, o.repo, "commit", "-q", "-m", "first")
	ctx := isoCtx(t)
	if err := o.c.RepoAdd(ctx, o.repo, "git"); err != nil {
		t.Fatalf("repo.add: %v", err)
	}
	trees, err := o.c.AllWorktrees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range trees {
		if (w.HostID == "" || w.HostID == "local") && realPath(filepath.Clean(w.Path)) == o.repo {
			o.space = w.WorktreeID
		}
	}
	if o.space == "" {
		t.Fatalf("repo.add made no worktree for the repository (%d worktrees)", len(trees))
	}
	return o
}

// guard refuses to go on unless the client talks to the temporary runtime (checkMeta), and the runtime that answers is
// the one the metadata names.
func (o *orcaIso) guard(t *testing.T) {
	t.Helper()
	runtimeID, err := o.checkMeta()
	if err != nil {
		t.Fatal(err)
	}
	st, err := o.c.Probe(isoCtx(t))
	if err != nil {
		t.Fatalf("status.get: %v", err)
	}
	if id := o.c.RuntimeID(); runtimeID != "" && id != "" && id != runtimeID {
		t.Fatalf("refusing: runtime %s answered, the metadata names %s", id, runtimeID)
	}
	t.Logf("isolated Orca %s, runtime protocol %d", st.AppVersion, st.RuntimeProtocolVersion)
}

// checkMeta is why the metadata the client is pinned to is not the temporary runtime's, nil when it is: it must be
// under the temporary root and not under the real home, every local socket it lists (what the client dials) must be
// under the temporary root, and a process it names must be the server this test started or have the temporary HOME.
// It returns the runtime id the metadata names.
func (o *orcaIso) checkMeta() (string, error) {
	under := func(path, dir string) bool {
		return strings.HasPrefix(filepath.Clean(path), dir+string(filepath.Separator))
	}
	if !under(o.meta, o.root) {
		return "", fmt.Errorf("refusing: the metadata %s is not under the temporary root", o.meta)
	}
	if real, err := os.UserHomeDir(); err == nil && real != "" && real != "/" && under(o.meta, real) {
		return "", fmt.Errorf("refusing: the metadata %s is under the real home", o.meta)
	}
	b, err := os.ReadFile(o.meta)
	if err != nil {
		return "", fmt.Errorf("refusing: %w", err)
	}
	var m struct {
		PID        int    `json:"pid"`
		RuntimeID  string `json:"runtimeId"`
		Transports []struct {
			Kind     string `json:"kind"`
			Endpoint string `json:"endpoint"`
		} `json:"transports"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", fmt.Errorf("refusing: the metadata does not read: %w", err)
	}
	local := 0
	for _, tr := range m.Transports {
		if tr.Kind != "unix" {
			continue
		}
		local++
		if !under(tr.Endpoint, o.root) {
			return "", fmt.Errorf("refusing: the metadata's socket %s is not under the temporary root", tr.Endpoint)
		}
	}
	if local == 0 {
		return "", errors.New("refusing: the metadata lists no local socket")
	}
	if m.PID != 0 && (o.cmd == nil || m.PID != o.cmd.Process.Pid) && !o.ours(m.PID) {
		return "", fmt.Errorf("refusing: the metadata names pid %d, not a process of the temporary HOME", m.PID)
	}
	return m.RuntimeID, nil
}

// ours: process pid runs with the temporary HOME (its /proc/<pid>/environ holds exactly HOME=<home>).
func (o *orcaIso) ours(pid int) bool {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	if err != nil {
		return false
	}
	return slices.Contains(strings.Split(string(b), "\x00"), "HOME="+o.home)
}

// processes are the PIDs of every process with the temporary HOME, this test's own process aside.
func (o *orcaIso) processes() []int {
	entries, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && pid != os.Getpid() && o.ours(pid) {
			out = append(out, pid)
		}
	}
	return out
}

// scan is the host's process scan with only the processes of the temporary HOME: a user's agents in their own Orca
// are never looked at.
func (o *orcaIso) scan() (map[string][]orcaProc, error) {
	all, err := scanOrcaProcs()
	out := map[string][]orcaProc{}
	for key, procs := range all {
		for _, p := range procs {
			if o.ours(p.pid) {
				out[key] = append(out[key], p)
			}
		}
	}
	return out, err
}

// stop ends the server this test started and every process with its temporary HOME (the terminal daemon, the shells,
// what ran in them), each by PID after checking its environment again, never by name; it fails the test when one is
// left. Then it removes the temporary root.
func (o *orcaIso) stop(t *testing.T) {
	t.Helper()
	running := func() bool {
		if o.exited == nil {
			return false
		}
		select {
		case <-o.exited:
			return false
		default:
			return true
		}
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		pids := o.processes()
		if running() && !slices.Contains(pids, o.cmd.Process.Pid) {
			pids = append(pids, o.cmd.Process.Pid) // the server itself, by the PID it was started with
		}
		if len(pids) == 0 {
			break
		}
		for _, pid := range pids {
			if running() && pid == o.cmd.Process.Pid || o.ours(pid) {
				_ = syscall.Kill(pid, sig)
			}
		}
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && (running() || len(o.processes()) > 0); {
			time.Sleep(100 * time.Millisecond) // sleep-ok: polls for the processes to exit, bounded by the deadline
		}
	}
	if left := o.processes(); len(left) > 0 || running() {
		t.Errorf("processes of the temporary HOME still running: %v (the server: %v)", left, running())
	}
	if t.Failed() {
		if b, err := os.ReadFile(filepath.Join(o.root, "serve.log")); err == nil {
			t.Logf("the server's log, its end:\n%s", lastLines(string(b), 40))
		}
	}
	_ = os.RemoveAll(o.root)
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func isoCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// git runs git in dir with only the temporary HOME's configuration and a placeholder identity.
func (o *orcaIso) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + o.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Persona Test",
		"GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Persona Test", "GIT_COMMITTER_EMAIL=test@example.com"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// shows waits for the pane's screen to show want at least n times.
func (o *orcaIso) shows(t *testing.T, pane host.PaneRef, want string, n int) {
	t.Helper()
	waitWithin(t, 20*time.Second, strconv.Itoa(n)+"× "+strconv.Quote(want)+" on the screen", func() bool {
		s, err := o.h.Read(isoCtx(t), pane, host.ReadOpts{Source: "visible", Lines: 60})
		return err == nil && strings.Count(s, want) >= n
	})
}

// inFront waits until Orca names program in front of the pane (want) or no longer does (!want).
func (o *orcaIso) inFront(t *testing.T, pane host.PaneRef, program string, want bool) {
	t.Helper()
	waitWithin(t, 20*time.Second, program+" in front: "+strconv.FormatBool(want), func() bool {
		names, err := o.h.PaneForeground(isoCtx(t), pane)
		return err == nil && len(names) > 0 && slices.Contains(names, program) == want
	})
}

// terminalGone waits until Orca lists no terminal for which gone is true.
func (o *orcaIso) terminalGone(t *testing.T, what string, gone func(orcart.Terminal) bool) {
	t.Helper()
	waitWithin(t, 20*time.Second, what, func() bool {
		terms, err := o.c.Terminals(isoCtx(t), false)
		return err == nil && !slices.ContainsFunc(terms.Terminals, gone)
	})
}

// A terminal opened for a start, a program started in it, text typed and keys pressed, then the terminal closed.
func TestOrcaIsolatedStartSendKeysClose(t *testing.T) {
	o := startOrcaIso(t)
	ctx := isoCtx(t)
	created, err := o.h.CreateSlot(ctx, o.space, o.repo, "iso-start")
	if err != nil {
		t.Fatalf("open a terminal for a start: %v", err)
	}
	pane := created.Pane
	o.inFront(t, pane, "cat", false) // the shell is up
	// A shell at rest takes no typed text: it would run it.
	if err := o.h.SendText(ctx, pane, "refused"); !errors.Is(err, host.ErrNotDelivered) {
		t.Fatalf("typing into a shell at rest = %v, want refused with nothing typed", err)
	}
	if err := o.h.Run(ctx, pane, "cat"); err != nil {
		t.Fatalf("start a program: %v", err)
	}
	if err := o.h.Run(ctx, pane, "cat"); !errors.Is(err, host.ErrNotDelivered) {
		t.Fatalf("a second start in the same terminal = %v, want refused", err)
	}
	o.inFront(t, pane, "cat", true)
	if err := o.h.SendText(ctx, pane, "persona-iso-line"); err != nil {
		t.Fatalf("type: %v", err)
	}
	if err := o.h.SendKeys(ctx, pane, "enter"); err != nil {
		t.Fatalf("enter: %v", err)
	}
	o.shows(t, pane, "persona-iso-line", 2) // the line as typed, and cat's copy of it
	if err := o.h.SendKeys(ctx, pane, "ctrl+c"); err != nil {
		t.Fatalf("ctrl+c: %v", err)
	}
	o.inFront(t, pane, "cat", false)
	if err := o.h.Close(ctx, pane, created.SpaceID, created.SlotID); err != nil {
		t.Fatalf("close: %v", err)
	}
	o.terminalGone(t, "the terminal closed", func(term orcart.Terminal) bool { return term.PaneKey() == pane.ID })
}

// A pane split in two and the new one closed, the tab renamed, a second tab closed whole, the worktree renamed.
func TestOrcaIsolatedSplitRenameCloseTab(t *testing.T) {
	o := startOrcaIso(t)
	ctx := isoCtx(t)
	first, err := o.h.OpenShell(ctx, o.space, o.repo, "iso-tab")
	if err != nil {
		t.Fatalf("open a shell: %v", err)
	}
	o.inFront(t, first.Pane, "cat", false)
	second, err := o.h.Split(ctx, first.Pane, "right", o.repo)
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	if second.ID == "" || second.ID == first.Pane.ID {
		t.Fatalf("the split made %v", second)
	}
	if !o.h.CanSplit() || !o.h.CanCloseSlot() {
		t.Fatalf("after a split the host offers split %v, close tab %v", o.h.CanSplit(), o.h.CanCloseSlot())
	}
	if err := o.h.Close(ctx, second, first.SpaceID, first.SlotID); err != nil {
		t.Fatalf("close the new pane: %v", err)
	}
	o.terminalGone(t, "the new pane closed", func(term orcart.Terminal) bool { return term.PaneKey() == second.ID })
	if err := o.h.RenameSlot(ctx, first.SlotID, "iso-renamed"); err != nil {
		t.Fatalf("rename the tab: %v", err)
	}
	waitWithin(t, 20*time.Second, "the tab's new name", func() bool {
		_, custom, err := o.c.TabNames(isoCtx(t), "id:"+o.space)
		return err == nil && custom[first.SlotID] == "iso-renamed"
	})
	other, err := o.h.OpenShell(ctx, o.space, o.repo, "iso-other")
	if err != nil {
		t.Fatalf("open a second tab: %v", err)
	}
	o.inFront(t, other.Pane, "cat", false)
	if err := o.h.CloseSlot(ctx, other.SlotID); err != nil {
		t.Fatalf("close the second tab: %v", err)
	}
	o.terminalGone(t, "the second tab closed", func(term orcart.Terminal) bool { return term.TabID == other.SlotID })
	if err := o.h.RenameSpace(ctx, o.space, "iso-space"); err != nil {
		t.Fatalf("rename the worktree: %v", err)
	}
	waitWithin(t, 20*time.Second, "the worktree's new name", func() bool {
		spaces, err := o.h.Spaces(isoCtx(t))
		return err == nil && slices.ContainsFunc(spaces, func(s host.Space) bool { return s.ID == o.space && s.DisplayName == "iso-space" })
	})
}

// A worktree made through Orca (New worktree…), then removed as an Agent's worktree is (worktree.rm), its branch kept.
func TestOrcaIsolatedWorktreeCreateRemove(t *testing.T) {
	o := startOrcaIso(t)
	ctx := isoCtx(t)
	created, err := o.h.CreateWorktree(ctx, o.space, "iso-wt", filepath.Join(o.h.WorktreesDir(o.home), "proj", "iso-wt"))
	if err != nil {
		t.Fatalf("create the worktree: %v", err)
	}
	if created.Branch != "iso-wt" || created.Path == "" || created.SpaceID == "" {
		t.Fatalf("created %+v", created)
	}
	if fi, err := os.Stat(created.Path); err != nil || !fi.IsDir() {
		t.Fatalf("the worktree's folder: %v", err)
	}
	w := o.h.agentWorktreeAt(ctx, created.Path)
	if w == nil {
		t.Fatalf("Orca does not list the new worktree at %s as one Persona may remove", created.Path)
	}
	n := &Node{home: o.home, paths: map[string]string{}, agents: map[string]host.Agent{}, panes: map[string]string{},
		panePIDs: map[string]panePID{}, state: newState(), cdirs: newClaudeDirs()}
	n.hosts = host.NewRegistry(o.h)
	res, done, err := n.orcaAgentWorktreeRemove(ctx, o.h, w, false, false)
	if err != nil || !done || !res.Removed || res.BranchDeleted {
		t.Fatalf("remove = %+v, done %v, err %v", res, done, err)
	}
	if _, err := os.Stat(created.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the worktree's folder is still there: %v", err)
	}
	if out := o.git(t, o.repo, "branch", "--list", "iso-wt"); !strings.Contains(out, "iso-wt") {
		t.Fatalf("the branch was not kept: %q", out)
	}
}

// #19323: a worktree pinned with Orca's own Pin (worktree.set {isPinned}, which the test sends as Orca's sidebar would)
// is a pinned space of the catalog, and unpinned again after Orca's Unpin; reading it writes nothing.
func TestOrcaIsolatedPinnedWorktree(t *testing.T) {
	o := startOrcaIso(t)
	pinned := func() bool {
		t.Helper()
		spaces, err := o.h.Spaces(isoCtx(t))
		if err != nil {
			t.Fatalf("catalog: %v", err)
		}
		i := slices.IndexFunc(spaces, func(s host.Space) bool { return s.ID == o.space })
		if i < 0 {
			t.Fatalf("the worktree %s is not in the catalog: %+v", o.space, spaces)
		}
		return spaces[i].Pinned
	}
	if pinned() {
		t.Fatal("a new worktree reads pinned")
	}
	for _, pin := range []bool{true, false} {
		if err := o.c.Call(isoCtx(t), orcart.CallTimeout, "worktree.set", map[string]any{"worktree": "id:" + o.space, "isPinned": pin}, nil); err != nil {
			t.Fatalf("Orca's Pin %v: %v", pin, err)
		}
		waitWithin(t, 20*time.Second, fmt.Sprintf("the catalog reads pinned %v", pin), func() bool { return pinned() == pin })
	}
}

// A terminal fitted to a phone's grid and given back (#19324): the window size of the shell's terminal follows, the
// fit is on disk while it lasts, and someone at the computer taking it back (terminal.restoreFit) is noticed and kept.
func TestOrcaIsolatedFitAndGiveBack(t *testing.T) {
	o := startOrcaIso(t)
	ctx := isoCtx(t)
	shell, err := o.h.OpenShell(ctx, o.space, o.repo, "iso-fit")
	if err != nil {
		t.Fatalf("open a shell: %v", err)
	}
	o.inFront(t, shell.Pane, "cat", false)
	if !o.h.CanFit() {
		t.Fatal("this Orca does not offer terminal.resizeForClient")
	}
	p, ok, err := o.h.inspect(ctx, shell.Pane.ID)
	if err != nil || !ok || p.ShellPID() <= 0 || !o.ours(p.ShellPID()) {
		t.Fatalf("the shell's process: %+v %v %v", p, ok, err)
	}
	size := func() string {
		c, r, err := herdr.TTYSize(isoCtx(t), p.ShellPID())
		if err != nil {
			return err.Error()
		}
		return strconv.Itoa(c) + "x" + strconv.Itoa(r)
	}
	home := size()
	if strings.Contains(home, " ") {
		t.Fatalf("the terminal's size: %s", home)
	}

	// Through the node: a drive fits it and keeps the record; letting go gives the size back and drops the record.
	n := &Node{home: o.home, dir: filepath.Join(o.root, "node"), agents: map[string]host.Agent{}, state: newState()}
	n.hosts = host.NewRegistry(o.h)
	id := "pane:" + shell.Pane.String()
	res, err := n.terminalFit(ctx, id, o.h, shell.Pane, termControl{Cols: 60, Rows: 20, Fit: true})
	if err != nil {
		t.Fatalf("fit: %v", err)
	}
	if res["fitted"] != true || res["cols"] != 60 || res["rows"] != 20 {
		t.Fatalf("fit = %v", res)
	}
	waitWithin(t, 10*time.Second, "the terminal at 60x20", func() bool { return size() == "60x20" })
	if _, err := os.Stat(filepath.Join(n.dir, fitsFile)); err != nil {
		t.Fatalf("no record of the fit: %v", err)
	}
	n.terminalUnwatch(id)
	waitWithin(t, 10*time.Second, "the computer's size back ("+home+")", func() bool { return size() == home })
	waitWithin(t, 10*time.Second, "the record dropped", func() bool {
		_, err := os.Stat(filepath.Join(n.dir, fitsFile))
		return errors.Is(err, os.ErrNotExist)
	})

	// Taken back at the computer: noticed, and nothing of Persona's is left to give back.
	cols, rows, hold, err := o.h.Fit(ctx, shell.Pane, 50, 18, false, func(string) error { return nil })
	if err != nil || cols != 50 || rows != 18 {
		t.Fatalf("fit = %dx%d, %v", cols, rows, err)
	}
	waitWithin(t, 10*time.Second, "the terminal at 50x18", func() bool { return size() == "50x18" })
	if err := o.h.FitHeld(ctx, hold); err != nil {
		t.Fatalf("held = %v", err)
	}
	term, err := o.h.terminal(ctx, shell.Pane.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.c.Call(ctx, orcart.CallTimeout, "terminal.restoreFit", map[string]any{"terminal": term.Handle}, nil); err != nil {
		t.Fatalf("terminal.restoreFit: %v", err)
	}
	waitWithin(t, 10*time.Second, "the computer's size back ("+home+")", func() bool { return size() == home })
	if err := o.h.FitHeld(ctx, hold); !errors.Is(err, host.ErrTakenBack) {
		t.Fatalf("held after the computer took it back = %v", err)
	}
	if err := o.h.Unfit(ctx, hold); err != nil {
		t.Fatalf("give back what was taken back = %v", err)
	}
	if got := size(); got != home {
		t.Fatalf("the terminal is %s, want the computer's %s", got, home)
	}
	if ms, on, err := o.c.AutoRestoreFit(ctx); err != nil {
		t.Fatalf("terminal.getAutoRestoreFit: %v", err)
	} else {
		t.Logf("Orca's own auto-restore: %d ms, on %v (read only)", ms, on)
	}
}

// A Git repository Orca holds as a folder project (#13363): Orca's worktree.create would only make a directory-level
// workspace in the checkout, so the task's worktree is made with Git on its own branch and Orca takes it in under the
// folder project's workspace; removing it as an Agent's worktree leaves the checkout to git and Orca forgets the
// project it was, the branch and the source folder kept.
func TestOrcaIsolatedFolderProjectWorktree(t *testing.T) {
	o := startOrcaIso(t)
	ctx := isoCtx(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull) // the node's own git calls read no configuration of the user's
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	fold := filepath.Join(o.root, "fold")
	o.git(t, o.root, "init", "-q", "-b", "main", fold)
	if err := os.WriteFile(filepath.Join(fold, "README.md"), []byte("folder\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.git(t, fold, "add", "README.md")
	o.git(t, fold, "commit", "-q", "-m", "first")
	if err := o.c.RepoAdd(ctx, fold, "folder"); err != nil {
		t.Fatalf("repo.add: %v", err)
	}
	space := ""
	trees, err := o.c.AllWorktrees(ctx)
	for _, w := range trees {
		if realPath(filepath.Clean(w.Path)) == fold {
			space = w.WorktreeID
		}
	}
	if err != nil || space == "" {
		t.Fatalf("the folder project's workspace: %v (%d worktrees)", err, len(trees))
	}
	path := filepath.Join(o.h.WorktreesDir(o.home), "fold", "task-todo_iso")
	created, err := o.h.CreateWorktree(ctx, space, "task/todo_iso", path)
	if err != nil {
		t.Fatalf("create the worktree: %v", err)
	}
	if created.Branch != "task/todo_iso" || created.Path != path || !strings.HasSuffix(created.SpaceID, "::"+path) {
		t.Fatalf("created %+v", created)
	}
	if got := strings.TrimSpace(o.git(t, path, "branch", "--show-current")); got != "task/todo_iso" {
		t.Fatalf("the checkout is on %q", got)
	}
	if got := strings.TrimSpace(o.git(t, fold, "branch", "--show-current")); got != "main" {
		t.Fatalf("the source checkout is on %q", got)
	}
	trees, _ = o.c.AllWorktrees(ctx)
	listed := false
	for _, w := range trees {
		if strings.Contains(w.WorktreeID, "::workspace:") {
			t.Errorf("a directory-level workspace was made: %s", w.WorktreeID)
		}
		if w.WorktreeID == created.SpaceID {
			listed = w.ParentWorktreeID == space && strings.TrimPrefix(w.Branch, "refs/heads/") == "task/todo_iso"
		}
	}
	if !listed {
		t.Fatalf("Orca does not list %s under the folder project's workspace", created.SpaceID)
	}
	// The Agent's tab opens in it by its id, as a start's does.
	tab, err := o.h.CreateSlot(ctx, created.SpaceID, created.Path, "iso-task")
	if err != nil || tab.SpaceID != created.SpaceID {
		t.Fatalf("open the task's terminal there: %+v %v", tab, err)
	}
	o.inFront(t, tab.Pane, "cat", false) // the shell is up
	if err := o.h.Close(ctx, tab.Pane, tab.SpaceID, tab.SlotID); err != nil {
		t.Fatalf("close: %v", err)
	}
	o.terminalGone(t, "the task's terminal closed", func(term orcart.Terminal) bool { return term.PaneKey() == tab.Pane.ID })

	n := &Node{home: o.home, paths: map[string]string{}, agents: map[string]host.Agent{}, panes: map[string]string{},
		panePIDs: map[string]panePID{}, state: newState(), cdirs: newClaudeDirs()}
	n.hosts = host.NewRegistry(o.h)
	res, err := n.worktreeRemove(ctx, "orca", created.Path, false, false)
	if err != nil || !res.Removed || res.BranchDeleted {
		t.Fatalf("remove = %+v, err %v", res, err)
	}
	if _, err := os.Stat(created.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the worktree's folder is still there: %v", err)
	}
	if out := o.git(t, fold, "branch", "--list", "task/todo_iso"); !strings.Contains(out, "task/todo_iso") {
		t.Fatalf("the branch was not kept: %q", out)
	}
	if _, err := os.Stat(filepath.Join(fold, "README.md")); err != nil {
		t.Fatalf("the source folder: %v", err)
	}
	trees, _ = o.c.AllWorktrees(ctx)
	for _, w := range trees {
		if w.WorktreeID == created.SpaceID || realPath(filepath.Clean(w.Path)) == realPath(path) {
			t.Fatalf("Orca still lists the removed worktree: %+v", w)
		}
	}
}

// isoAgyConversation is the conversation the agy test holds open: a placeholder, not one agy made.
const isoAgyConversation = "5d0c4f3e-8a2b-4c1d-9e7f-6a5b4c3d2e1f"

// node is a node whose only engine is the isolated Orca and whose home, so its Antigravity data directory, is the
// temporary HOME, beside a stand-in for the Antigravity companion that lists the sessions given (it has no peer: a call
// that reached it would fail).
func (o *orcaIso) node(t *testing.T, companion ...proto.Session) *Node {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, _ := testNode(t)
	n.home, n.dir, n.bin = o.home, filepath.Join(o.root, "persona"), "/tmp/persona-test/personad"
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	n.hosts = host.NewRegistry(o.h)
	n.eng.name = proto.EngineOrca
	n.panes, n.panePIDs, n.modes, n.driving = map[string]string{}, map[string]panePID{}, map[string]sessionModes{}, map[string]bool{}
	n.files, n.metas, n.bgScans = map[string]*transcript.File{}, map[string]quickMeta{}, map[string]*bgScan{}
	n.runtimes = newRuntimeRegistry()
	c := n.runtimes.add(nil)
	c.ready, c.hello.Runtime = true, agyAgent
	n.runtimes.setSessions(c, companion)
	return n
}

// isoAgyRows are the agy sessions the node lists, as "session@pane (title)".
func isoAgyRows(t *testing.T, n *Node) []string {
	t.Helper()
	var rows []string
	for _, s := range listSessions(t, n) {
		if s.Agent == agyAgent {
			rows = append(rows, s.SessionID+"@"+s.PaneID+" ("+s.Title+")")
		}
	}
	return rows
}

// An Antigravity CLI (agy) in an Orca terminal on Linux (#16531). The real agy starts fresh in the temporary HOME: it
// is signed out, so it stops at its sign-in screen (nothing signs in, no model is called), and it holds the
// conversation's presence/<conversation>.lock the way an agy with a conversation open does (an exclusive flock on a
// file it keeps open; here the shell that starts it takes the lock and agy inherits it). The node's Orca host lists the
// terminal as an agy pane, reads the conversation from the lock through /proc, merges the companion's
// agy-<conversation> row into the pane's, and a call that drives that row goes to the pane instead of being refused as
// agy_in_terminal; once the terminal closes the lock is free and the companion has the conversation again. A signed-out
// agy takes no message, so the message goes to a stand-in Persona sees as agy (`exec -a agy cat`, holding the same
// lock) in a second terminal: it is typed there and shows on the screen, and the send is confirmed once the
// conversation records it, as agy records a message it took. Skipped when agy is not installed (PERSONA_ORCA_ISO_AGY
// names it, else PATH).
func TestOrcaIsolatedAgy(t *testing.T) {
	agy := os.Getenv("PERSONA_ORCA_ISO_AGY")
	if agy == "" {
		agy, _ = exec.LookPath(agyAgent)
	}
	if agy == "" {
		t.Skip("agy is not installed: put it on PATH or name it in PERSONA_ORCA_ISO_AGY")
	}
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock(1) is not installed")
	}
	o := startOrcaIso(t)
	ctx := isoCtx(t)
	conv, row := isoAgyConversation, agyAgent+"-"+isoAgyConversation
	data := filepath.Join(o.home, ".gemini", "antigravity-cli")
	lock := filepath.Join(data, "presence", conv+".lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	file := agyTestFile(t, data, conv, `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"<USER_REQUEST>\nFix the auth bug\n</USER_REQUEST>"}`+"\n")
	n := o.node(t, proto.Session{SessionID: row, Agent: agyAgent, Cwd: o.repo, Status: proto.StatusIdle, Title: "Isolated agy task"})
	holding := func(program string) string {
		return "( exec 9>" + shellQuote(lock) + " && flock -x 9 && exec " + program + " )"
	}
	agyIn := func(pane host.PaneRef) []int {
		staleScan(o.h)
		pids, err := o.h.PaneProcesses(isoCtx(t), pane)
		if err != nil {
			t.Logf("the process scan: %v", err)
		}
		return pids
	}

	// The real agy.
	created, err := o.h.CreateSlot(ctx, o.space, o.repo, "iso-agy")
	if err != nil {
		t.Fatalf("open a terminal for agy: %v", err)
	}
	pane, paneID := created.Pane, created.Pane.String()
	o.inFront(t, pane, "cat", false) // the shell is up
	// With its self-update off, so it never replaces the installed binary.
	if err := o.h.Run(ctx, pane, holding("env AGY_CLI_DISABLE_AUTO_UPDATE=true "+shellQuote(agy))); err != nil {
		t.Fatalf("start agy: %v", err)
	}
	waitWithin(t, 90*time.Second, "agy's first screen", func() bool {
		s, err := o.h.Read(isoCtx(t), pane, host.ReadOpts{Source: "visible", Lines: 60})
		return err == nil && strings.Contains(s, "Antigravity")
	})
	waitWithin(t, 20*time.Second, "agy in front in the terminal, by the process scan", func() bool { return len(agyIn(pane)) > 0 })
	pids := agyIn(pane)
	bin, err := filepath.EvalSymlinks(agy)
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range pids {
		if exe, _ := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe")); exe != bin {
			t.Fatalf("the scan took pid %d (%s) for the pane's agy, not the agy binary", pid, exe)
		}
	}
	agents, err := o.h.Agents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(agents, func(a host.Agent) bool { return a.PaneID == paneID })
	if i < 0 || agents[i].Agent != agyAgent {
		t.Fatalf("Orca's agent panes %+v, want %s as agy", agents, paneID)
	}
	t.Logf("the pane as the Orca host lists it: agent %s, state %q, title %q (raw %q)", agents[i].Agent,
		agents[i].AgentStatus, agents[i].Title, agents[i].RawTitle)
	if term, err := o.h.terminal(ctx, pane.ID, true); err == nil {
		var st json.RawMessage
		err := o.c.Call(ctx, orcart.CallTimeout, "terminal.agentStatus", map[string]any{"terminal": term.Handle}, &st)
		t.Logf("Orca's own reading: identity %q, terminal.agentStatus %s (%v)", term.AgentIdentity, st, err)
	}
	for _, pid := range pids {
		if got := agyPresenceOf(ctx, pid); got != conv {
			t.Fatalf("pid %d's open presence lock reads %q, want %s", pid, got, conv)
		}
	}
	if st := agyPresenceLockState(lock); st != agyLockHeld {
		t.Fatalf("the lock's state %v, want held (/proc/locks)", st)
	}
	paneRow := otherSession(host.Agent{Agent: agyAgent, PaneID: paneID})
	if rows := isoAgyRows(t, n); len(rows) != 1 || !strings.HasPrefix(rows[0], paneRow+"@"+paneID+" (Isolated agy task)") {
		t.Fatalf("agy rows %q, want the Orca pane's %s alone, titled as the companion titles it", rows, paneRow)
	}
	if id, a, held := n.agyOpenCall("session.send", row); !held || id != paneRow || a.PaneID != paneID {
		t.Fatalf("a send to %s goes to %q (pane %q, held %v), want the Orca pane's row", row, id, a.PaneID, held)
	}
	// Signed out, agy shows a choice (its sign-in), which Orca (1.4.277 and later know agy) reads as waiting on the
	// user: a message goes to the pane and is refused there as a dialog, with nothing typed, never as agy_in_terminal.
	// An Orca that does not read it so would let the message in and its enter pick a sign-in: not sent then.
	if agents[i].AgentStatus != proto.StatusBlocked {
		t.Logf("Orca does not read agy's sign-in as waiting on the user (%q): no message sent to it", agents[i].AgentStatus)
	} else {
		const early = "persona-iso-agy-early"
		if _, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": early}); err == nil {
			t.Fatalf("agy's sign-in took a message")
		} else if code, data := refusalOf(t, err); code == codeAgyInTerminal || data["delivered"] != "none" {
			t.Fatalf("a send while agy shows its sign-in = %v (%s, %v), want refused at the pane with nothing typed", err, code, data)
		} else {
			t.Logf("a send while agy shows its sign-in: refused as %s, delivered %v", code, data["delivered"])
		}
		if s, err := o.h.Read(ctx, pane, host.ReadOpts{Source: "visible", Lines: 60}); err != nil || strings.Contains(s, early) {
			t.Fatalf("the refused message reached agy's screen (%v)", err)
		}
	}

	// The terminal closes: agy exits with it, the lock is free, and the companion has the conversation again.
	if err := o.h.Close(ctx, pane, created.SpaceID, created.SlotID); err != nil {
		t.Fatalf("close agy's terminal: %v", err)
	}
	o.terminalGone(t, "agy's terminal closed", func(term orcart.Terminal) bool { return term.PaneKey() == pane.ID })
	waitWithin(t, 20*time.Second, "the presence lock free", func() bool { return agyPresenceLockState(lock) == agyLockFree })
	staleScan(o.h)
	if err := n.refreshHosts(ctx); err != nil {
		t.Fatal(err)
	}
	if id, _, held := n.agyOpenCall("session.send", row); held || id != "" {
		t.Fatalf("with the terminal closed a send to %s goes to %q (held %v), want the companion", row, id, held)
	}

	// The message, to a stand-in agy holding the lock in a second terminal.
	second, err := o.h.CreateSlot(ctx, o.space, o.repo, "iso-agy-send")
	if err != nil {
		t.Fatalf("open a second terminal: %v", err)
	}
	o.inFront(t, second.Pane, "cat", false)
	if err := o.h.Run(ctx, second.Pane, holding("-a agy cat")); err != nil {
		t.Fatalf("start the stand-in: %v", err)
	}
	waitWithin(t, 20*time.Second, "the stand-in in front, by the process scan", func() bool { return len(agyIn(second.Pane)) > 0 })
	secondRow := otherSession(host.Agent{Agent: agyAgent, PaneID: second.Pane.String()})
	if rows := isoAgyRows(t, n); len(rows) != 1 || !strings.HasPrefix(rows[0], secondRow+"@"+second.Pane.String()) {
		t.Fatalf("agy rows %q, want the second terminal's %s alone", rows, secondRow)
	}
	const msg = "persona-iso-agy-message"
	recorded := make(chan error, 1)
	go func() { // plays agy: once the message is in its input, the conversation records it
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if s, err := o.h.Read(context.Background(), second.Pane, host.ReadOpts{Source: "visible", Lines: 60}); err == nil && strings.Contains(s, msg) {
				f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0o600)
				if err == nil {
					_, err = fmt.Fprintf(f, `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\n%s\n</USER_REQUEST>"}`+"\n",
						time.Now().UTC().Format(time.RFC3339Nano), msg)
					if cerr := f.Close(); err == nil {
						err = cerr
					}
				}
				recorded <- err
				return
			}
			time.Sleep(100 * time.Millisecond) // sleep-ok: polls the screen, bounded by the deadline
		}
		recorded <- errors.New("the message never showed on the screen")
	}()
	if res, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": msg}); err != nil || res["ok"] != true {
		t.Fatalf("send to %s while a terminal's agy has it open = %v, %v; want delivered to the terminal", row, res, err)
	}
	if err := <-recorded; err != nil {
		t.Fatal(err)
	}
	t.Logf("the message was typed into the second terminal and the send confirmed")
	if _, err := request(t, n, "session.interrupt", map[string]any{"session_id": row}); err != nil {
		t.Fatalf("interrupt %s: %v", row, err)
	}
}

// The tests refuse to write to any Orca but the temporary one: metadata outside the temporary root (a user's profile),
// a socket outside it, none at all, or a process that is not of the temporary HOME. No server is needed for this one.
func TestOrcaIsolatedRefusesAnotherProfile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the isolation checks read /proc")
	}
	root, profile := t.TempDir(), t.TempDir()
	o := &orcaIso{root: root, home: filepath.Join(root, "home")}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unix := func(socket string) string {
		return `{"runtimeId":"r1","transports":[{"kind":"unix","endpoint":"` + socket + `"}]}`
	}
	elsewhere := filepath.Join(profile, ".config", "orca", "orca-runtime.json") // a profile that is not the test's
	write(elsewhere, unix(filepath.Join(profile, "o.sock")))
	inside := filepath.Join(o.home, ".local", "share", "Orca", "orca-runtime.json")
	for _, tc := range []struct{ name, meta, body string }{
		{"metadata of another profile", elsewhere, ""},
		{"a socket outside the temporary root", inside, unix(filepath.Join(profile, "o.sock"))},
		{"no local socket", inside, `{"runtimeId":"r1","transports":[{"kind":"websocket","endpoint":"ws://127.0.0.1:1"}]}`},
		{"a process of another HOME", inside, `{"pid":` + strconv.Itoa(os.Getpid()) + `,"transports":[{"kind":"unix","endpoint":"` +
			filepath.Join(root, "o.sock") + `"}]}`},
	} {
		if tc.body != "" {
			write(tc.meta, tc.body)
		}
		o.meta = tc.meta
		if _, err := o.checkMeta(); err == nil || !strings.HasPrefix(err.Error(), "refusing") {
			t.Errorf("%s: checkMeta = %v, want a refusal", tc.name, err)
		}
	}
	write(inside, unix(filepath.Join(root, "o.sock")))
	o.meta = inside
	if id, err := o.checkMeta(); err != nil || id != "r1" {
		t.Errorf("the temporary runtime's metadata: %q, %v", id, err)
	}
}
