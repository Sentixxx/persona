//go:build unix

package forgecli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

func TestRunnerKillsProcessGroup(t *testing.T) {
	for _, mode := range []string{"timeout", "cancel", "orphan"} {
		t.Run(mode, func(t *testing.T) {
			p := exampleProvider(t)
			p.timeout = time.Second
			if mode == "cancel" {
				p.timeout = 5 * time.Second
			}
			r := newRunner(p)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ready := filepath.Join(t.TempDir(), "child.pid")
			argv := []string{fixture(t), "child", ready, mode}
			done := make(chan error, 1)
			go func() {
				_, err := r.run(ctx, argv)
				done <- err
			}()
			raw := waitFile(t, ready)
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			id := osproc.Identify(pid)
			if id.Start == "" {
				t.Fatal("child was already gone before cancellation or timeout")
			}
			t.Cleanup(func() { _ = id.KillIfStill(pid) })
			want := context.DeadlineExceeded
			if mode == "cancel" {
				want = context.Canceled
				cancel()
			}
			select {
			case err := <-done:
				if !errors.Is(err, want) {
					t.Fatalf("runner returned %v, want %v", err, want)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("runner did not finish")
			}
			waitFor(t, func() bool { return !id.StillIs(pid) }, "child still ran after the group was killed")
		})
	}
}

func TestRunnerCleansUpRedirectedChildOnSuccess(t *testing.T) {
	r := newRunner(exampleProvider(t))
	path := filepath.Join(t.TempDir(), "child.pid")
	if _, err := r.run(t.Context(), []string{fixture(t), "child", path, "redirected"}); err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(waitFile(t, path))))
	if err != nil {
		t.Fatal(err)
	}
	id := osproc.Identify(pid)
	t.Cleanup(func() { _ = id.KillIfStill(pid) })
	waitFor(t, func() bool { return !id.StillIs(pid) }, "redirected child outlived successful command")
}

func TestRunnerConcurrencyLimit(t *testing.T) {
	p := exampleProvider(t)
	p.timeout = 10 * time.Second
	r := newRunner(p)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 2)
	binary := fixture(t)
	for _, id := range []string{"one", "two"} {
		go func() {
			_, err := r.run(ctx, []string{binary, "hold", dir, id})
			done <- err
		}()
	}
	for _, id := range []string{"one", "two"} {
		waitFile(t, filepath.Join(dir, id+".entered"))
	}
	waitCtx, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	if _, err := r.run(waitCtx, []string{binary, "hold", dir, "three"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("operation waiting for a slot = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "three.entered")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("third operation was launched above the concurrency limit: %v", err)
	}
	writeFile(t, filepath.Join(dir, "release"), "")
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.run(ctx, []string{binary, "hold", dir, "three"}); err != nil {
		t.Fatalf("operation after slot release = %v", err)
	}
}

func TestRunnerPassesOptionLikeCommentBodyAsValue(t *testing.T) {
	r := newRunner(exampleProvider(t))
	const thread = "team/project#7"
	const body = "--repo=other/x"
	for _, tt := range []struct {
		name string
		args []string
	}{
		{"flag value", []string{"--thread", "{thread}", "--body={body}"}},
		{"after separator", []string{"--", "{thread}", "{body}"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			posted := filepath.Join(t.TempDir(), "comment")
			template := append([]string{fixture(t), "comment", posted}, tt.args...)
			if _, err := r.run(t.Context(), bindArgs(template, thread, body)); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(posted)
			if err != nil || string(got) != thread+"\n"+body+"\n" {
				t.Fatalf("posted arguments = %q, %v", got, err)
			}
		})
	}
}

func TestRunnerChecksAuthOnStdoutAndBoundsOutput(t *testing.T) {
	r := newRunner(exampleProvider(t))
	if _, err := r.run(t.Context(), []string{fixture(t), "auth-stdout"}); !errors.As(err, new(authExpiredError)) {
		t.Fatalf("expected typed auth error, got %v", err)
	}
	if output, err := r.run(t.Context(), []string{fixture(t), "large"}); !errors.Is(err, errOutputLimit) || len(output) != 0 {
		t.Fatalf("oversized output = %d bytes, %v", len(output), err)
	}
}

func waitFile(t *testing.T, path string) []byte {
	t.Helper()
	var raw []byte
	waitFor(t, func() bool {
		raw, _ = os.ReadFile(path)
		return len(raw) > 0
	}, "fixture did not create "+filepath.Base(path))
	return raw
}

func waitFor(t *testing.T, ready func() bool, failure string) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for !ready() {
		select {
		case <-timer.C:
			t.Fatal(failure)
		case <-poll.C:
		}
	}
}
