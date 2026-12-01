//go:build !windows

package noderunner

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
)

func runnerDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "nr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err = os.MkdirAll(filepath.Join(dir, "run", "runners"), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestReclaimRunnerProcess is the runner of the reclaim tests, in a process of its own as `personad runner` is:
// Reclaim stops and kills runners by their process identity, never the test's own.
func TestReclaimRunnerProcess(t *testing.T) {
	dir, conv := os.Getenv("PERSONA_TEST_RECLAIM_DIR"), os.Getenv("PERSONA_TEST_RECLAIM_CONV")
	if dir == "" || conv == "" {
		return
	}
	if err := Run(context.Background(), Options{dataDir: dir, conv: conv, command: []string{os.Args[0], "-test.run=^TestRunnerChild$"}}); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func runIn(t *testing.T, dir, conv string) (runnerproto.Metadata, <-chan error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestReclaimRunnerProcess$")
	cmd.Env = append(os.Environ(), "PERSONA_RUNNER_TEST_CHILD=1", "PERSONA_TEST_RECLAIM_DIR="+dir, "PERSONA_TEST_RECLAIM_CONV="+conv)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	waited := make(chan struct{})
	go func() { done <- cmd.Wait(); close(waited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-waited:
		case <-time.After(5 * time.Second):
		}
	})
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("runner failed: %v", err)
		case <-deadline.C:
			t.Fatal("metadata timeout")
		case <-tick.C:
			if m, e := ReadMetadata(filepath.Join(dir, "run", "runners", conv+".json")); e == nil {
				if m.PID != cmd.Process.Pid {
					t.Fatalf("runner pid %d, process %d", m.PID, cmd.Process.Pid)
				}
				return m, done
			}
		}
	}
}

// staleSocket leaves a socket file at path that nobody accepts on, as a process killed outright does.
func staleSocket(t *testing.T, path string) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	if _, err = os.Lstat(path); err != nil {
		t.Fatal(err)
	}
}

// deadIdentity is the exact identity of a process that has ended and been reaped.
func deadIdentity(t *testing.T) (int, string) {
	t.Helper()
	cmd := exec.Command("sh", "-c", "exec sleep 30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	id := osproc.Identify(cmd.Process.Pid)
	if id.Start == "" {
		t.Fatal("no identity")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return cmd.Process.Pid, id.Start
}

func assertGone(t *testing.T, dir, conv string) {
	t.Helper()
	root := filepath.Join(dir, "run", "runners")
	for _, name := range []string{".sock", ".json", ".events", ".sock.boot", ".gate"} {
		if _, err := os.Lstat(filepath.Join(root, conv+name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s%s left behind: %v", conv, name, err)
		}
	}
}

func TestReclaimWithNothingLeft(t *testing.T) {
	dir := runnerDir(t)
	r, err := Reclaim(context.Background(), dir, "fresh")
	if err != nil || r != ReclaimNone {
		t.Fatalf("got %q, %v", r, err)
	}
	if _, err = Reclaim(context.Background(), dir, "../escape"); err == nil {
		t.Fatal("invalid conversation id accepted")
	}
	if got, err := ReclaimAll(context.Background(), filepath.Join(dir, "absent")); err != nil || len(got) != 0 {
		t.Fatalf("absent directory: %v, %v", got, err)
	}
}

// A busy runner whose node died is never stopped by the orphan hook, and its names block every later launch for
// the conversation. Reclaim stops it through runner_v1 and frees the names for a new runner.
func TestReclaimStopsOrphanedBusyRunner(t *testing.T) {
	dir := runnerDir(t)
	m, done := runIn(t, dir, "orphan")
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("working\n")})
	if string(next(t, c).Data) != "working" {
		t.Fatal("runner did not answer")
	}
	c.Close() // the node is gone: no controller, never marked idle
	if err := Run(context.Background(), Options{dataDir: dir, conv: "orphan", command: []string{os.Args[0]}}); err == nil {
		t.Fatal("a second runner started beside the orphan")
	}
	r, err := Reclaim(context.Background(), dir, "orphan")
	if err != nil || r != ReclaimStopped {
		t.Fatalf("got %q, %v", r, err)
	}
	waitExit(t, done)
	if (osproc.ProcIdentity{Start: m.StartTime}).StillIs(m.PID) {
		t.Fatal("runner still running")
	}
	if m.ChildPID > 1 && (osproc.ProcIdentity{Start: m.ChildStartTime}).StillIs(m.ChildPID) {
		t.Fatal("orphaned CLI still running")
	}
	assertGone(t, dir, "orphan")
	m2, done2 := runIn(t, dir, "orphan")
	c2 := dial(t, m2, 0)
	send(t, c2, runnerproto.Request{Type: "input", Data: []byte("quit\n")})
	c2.Close()
	waitExit(t, done2)
}

// A runner killed outright leaves its socket, metadata and spill directory with no owner; a node that died during a
// launch leaves its bootstrap rendezvous and gate socket. Each one alone makes the next launch fail.
func TestReclaimRemovesNamesWithoutOwner(t *testing.T) {
	dir := runnerDir(t)
	root := filepath.Join(dir, "run", "runners")
	socket := filepath.Join(root, "stale.sock")
	pid, start := deadIdentity(t)
	meta, _ := json.Marshal(runnerproto.Metadata{Conv: "stale", PID: pid, StartTime: start, RunnerProtocol: runnerproto.Protocol, Socket: socket})
	if err := os.WriteFile(filepath.Join(root, "stale.json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "stale.events"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "stale.events", "000001.jsonl"), []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	staleSocket(t, socket)
	staleSocket(t, socket+".boot")
	staleSocket(t, filepath.Join(root, "stale.gate"))
	if err := Run(context.Background(), Options{dataDir: dir, conv: "stale", command: []string{os.Args[0]}}); err == nil {
		t.Fatal("runner started over stale names")
	}
	r, err := Reclaim(context.Background(), dir, "stale")
	if err != nil || r != ReclaimStale {
		t.Fatalf("got %q, %v", r, err)
	}
	assertGone(t, dir, "stale")
	m, done := runIn(t, dir, "stale")
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: "input", Data: []byte("quit\n")})
	c.Close()
	waitExit(t, done)
}

// A listener answering on the conversation's socket without metadata is a launch in progress: nothing is removed.
func TestReclaimLeavesLaunchInProgress(t *testing.T) {
	dir := runnerDir(t)
	socket := filepath.Join(dir, "run", "runners", "busy.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	r, err := Reclaim(context.Background(), dir, "busy")
	if !errors.Is(err, ErrEndpointInUse) || r != ReclaimStale {
		t.Fatalf("got %q, %v", r, err)
	}
	if _, err = os.Lstat(socket); err != nil {
		t.Fatalf("live socket removed: %v", err)
	}
	boot := filepath.Join(dir, "run", "runners", "boot.sock.boot")
	bl, err := net.Listen("unix", boot)
	if err != nil {
		t.Fatal(err)
	}
	defer bl.Close()
	if _, err = Reclaim(context.Background(), dir, "boot"); !errors.Is(err, ErrEndpointInUse) {
		t.Fatalf("live bootstrap: %v", err)
	}
	if _, err = os.Lstat(boot); err != nil {
		t.Fatalf("live bootstrap removed: %v", err)
	}
}

// Metadata naming a live process that does not answer runner_v1 (a wedged runner) is stopped by its exact identity.
func TestReclaimKillsUnresponsiveRunner(t *testing.T) {
	old := reclaimStopWait
	reclaimStopWait = 100 * time.Millisecond
	t.Cleanup(func() { reclaimStopWait = old })
	dir := runnerDir(t)
	root := filepath.Join(dir, "run", "runners")
	cmd := exec.Command("sh", "-c", "exec sleep 30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-waited })
	id := osproc.Identify(cmd.Process.Pid)
	socket := filepath.Join(root, "wedged.sock")
	meta, _ := json.Marshal(runnerproto.Metadata{Conv: "wedged", PID: cmd.Process.Pid, StartTime: id.Start, RunnerProtocol: runnerproto.Protocol, Socket: socket})
	if err := os.WriteFile(filepath.Join(root, "wedged.json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	staleSocket(t, socket)
	r, err := Reclaim(context.Background(), dir, "wedged")
	if err != nil || r != ReclaimStopped {
		t.Fatalf("got %q, %v", r, err)
	}
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("wedged runner not killed")
	}
	assertGone(t, dir, "wedged")
}

// Metadata whose pid was reused by an unrelated process never gets that process killed.
func TestReclaimNeverKillsReusedPID(t *testing.T) {
	dir := runnerDir(t)
	root := filepath.Join(dir, "run", "runners")
	cmd := exec.Command("sh", "-c", "exec sleep 30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	socket := filepath.Join(root, "reused.sock")
	meta, _ := json.Marshal(runnerproto.Metadata{Conv: "reused", PID: cmd.Process.Pid, StartTime: "1", ChildPID: cmd.Process.Pid, ChildStartTime: "1", RunnerProtocol: runnerproto.Protocol, Socket: socket})
	if err := os.WriteFile(filepath.Join(root, "reused.json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Reclaim(context.Background(), dir, "reused")
	if err != nil || r != ReclaimStale {
		t.Fatalf("got %q, %v", r, err)
	}
	if !osproc.Identify(cmd.Process.Pid).StillIs(cmd.Process.Pid) {
		t.Fatal("unrelated process with a reused pid was killed")
	}
	assertGone(t, dir, "reused")
}

func TestReclaimAllSweepsEveryConversation(t *testing.T) {
	dir := runnerDir(t)
	root := filepath.Join(dir, "run", "runners")
	m, done := runIn(t, dir, "live")
	staleSocket(t, filepath.Join(root, "gone.sock.boot"))
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ReclaimAll(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["live"] != ReclaimStopped || got["gone"] != ReclaimStale {
		t.Fatalf("swept %v", got)
	}
	waitExit(t, done)
	if (osproc.ProcIdentity{Start: m.StartTime}).StillIs(m.PID) {
		t.Fatal("runner still running")
	}
	assertGone(t, dir, "live")
	assertGone(t, dir, "gone")
	if _, err = os.Stat(filepath.Join(root, "notes.txt")); err != nil {
		t.Fatal("unrelated file removed")
	}
}
