//go:build !windows

package noderunner

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
)

// A runner in a process of its own outlives its first controller: a second one, knowing only the runner's identity and
// the sequence the first applied, adopts it and gets exactly the later output, including what came while nobody read.
func TestAdoptResumesAfterAppliedSequence(t *testing.T) {
	dir := runnerDir(t)
	m, done := runIn(t, dir, "conv-a")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first := dial(t, m, 0)
	send(t, first, runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("one\ntwo\n")})
	if e := next(t, first); e.Seq != 1 || string(e.Data) != "one" {
		t.Fatalf("first event %+v", e)
	}
	// The first controller applied seq 1 and goes away (its process ends) before it read seq 2.
	first.Close()
	located, err := Locate(ctx, dir, "conv-a", m.PID, m.StartTime)
	if err != nil || located.PID != m.PID {
		t.Fatalf("locate: %+v %v", located, err)
	}
	// Output produced while nobody controls the runner lands in its journal.
	gap := dial(t, m, 2)
	send(t, gap, runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("three\n")})
	gap.Close()
	time.Sleep(100 * time.Millisecond)
	c, adopted, err := Adopt(ctx, dir, "conv-a", m.PID, m.StartTime, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if adopted.ChildPID != m.ChildPID {
		t.Fatalf("adopted another runner: %+v", adopted)
	}
	for i, want := range []string{"two", "three"} {
		e := next(t, c)
		if e.Seq != uint64(i+2) || string(e.Data) != want {
			t.Fatalf("replay %d: %+v", i, e)
		}
	}
	send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("quit\n")})
	waitExit(t, done)
}

// Adopt refuses a runner that is not the one recorded: another start time (a reused pid, a newer launch) or none.
func TestAdoptRefusesAnotherRunner(t *testing.T) {
	dir := runnerDir(t)
	m, done := runIn(t, dir, "conv-b")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, _, err := Adopt(ctx, dir, "conv-b", m.PID, m.StartTime+"x", 0); !errors.Is(err, ErrRunnerReplaced) {
		t.Fatalf("another identity adopted: %v", err)
	}
	if _, _, err := Adopt(ctx, dir, "conv-none", m.PID, m.StartTime, 0); err == nil {
		t.Fatal("a conversation without a runner adopted")
	}
	if _, _, err := Adopt(ctx, dir, "../bad", m.PID, m.StartTime, 0); err == nil {
		t.Fatal("an invalid id adopted")
	}
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("quit\n")})
	waitExit(t, done)
	if _, err := Locate(ctx, dir, "conv-b", m.PID, m.StartTime); err == nil {
		t.Fatal("an ended runner located")
	}
}

// The gate socket name a dead node left is freed for the next one; a live listener is never unlinked.
func TestReleaseGate(t *testing.T) {
	dir := runnerDir(t)
	ctx := context.Background()
	path, err := GatePath(dir, "conv-g")
	if err != nil || filepath.Base(path) != "conv-g.gate" {
		t.Fatal(path, err)
	}
	if err := ReleaseGate(ctx, dir, "conv-g"); err != nil {
		t.Fatalf("nothing to release: %v", err)
	}
	staleSocket(t, path)
	if err := ReleaseGate(ctx, dir, "conv-g"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale gate name kept")
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	if err := ReleaseGate(ctx, dir, "conv-g"); !errors.Is(err, ErrEndpointInUse) {
		t.Fatalf("live gate released: %v", err)
	}
}

// ReclaimAllExcept leaves the conversations a starting node adopts alone and reclaims the rest.
func TestReclaimAllExceptKeepsAdopted(t *testing.T) {
	dir := runnerDir(t)
	kept, keptDone := runIn(t, dir, "kept")
	gone, goneDone := runIn(t, dir, "gone")
	got, err := ReclaimAllExcept(context.Background(), dir, map[string]bool{"kept": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["gone"] != ReclaimStopped {
		t.Fatalf("reclaimed %v", got)
	}
	waitExit(t, goneDone)
	if (osproc.ProcIdentity{Start: gone.StartTime}).StillIs(gone.PID) {
		t.Fatal("reclaimed runner still running")
	}
	if !(osproc.ProcIdentity{Start: kept.StartTime}).StillIs(kept.PID) {
		t.Fatal("kept runner stopped")
	}
	c := dial(t, kept, 0)
	send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("quit\n")})
	waitExit(t, keptDone)
}

// Settle, for an adopted runner whose control stream ended, stops a CLI still running and removes the runner's names
// once it is gone.
func TestSettleAdoptedRunner(t *testing.T) {
	dir := runnerDir(t)
	m, done := runIn(t, dir, "conv-s")
	Settle(m)
	waitExit(t, done)
	assertGone(t, dir, "conv-s")
}
