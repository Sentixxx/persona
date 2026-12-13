package node

import (
	"os"
	"testing"
	"time"
)

func TestHookBypassRequiresMatchingStart(t *testing.T) {
	pid := os.Getpid()
	start := procStartMark(pid)
	if start == "" {
		t.Skip("process start marks unavailable")
	}
	old := processArgv
	reads := 0
	processArgv = func(got int) ([]string, error) {
		if got != pid {
			t.Fatalf("read argv of PID %d, want %d", got, pid)
		}
		reads++
		return []string{"claude", "--dangerously-skip-permissions"}, nil
	}
	t.Cleanup(func() { processArgv = old })
	for _, tc := range []struct {
		name, start string
		want        bool
	}{
		{"matching", start, true},
		{"reused PID", start + "1", false},
		{"missing start", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads = 0
			h := &hookTurns{}
			h.agent("session", pid, tc.start, time.Now())
			h.agent("session", pid, tc.start, time.Now())
			if got := h.canBypass("session"); got != tc.want {
				t.Fatalf("canBypass = %v, want %v", got, tc.want)
			}
			wantReads := 0
			if tc.want {
				wantReads = 1
			}
			if reads != wantReads {
				t.Fatalf("argv reads = %d, want %d", reads, wantReads)
			}
		})
	}
	h := &hookTurns{}
	h.agent("session", pid, start, time.Now())
	h.agent("session", pid, start+"1", time.Now())
	if h.canBypass("session") {
		t.Fatal("reused PID retained cached bypass")
	}
}

func TestDiscoveredBypassWithoutStartIsNotCached(t *testing.T) {
	node, _ := listNode(t)
	node.hooks = &hookTurns{}
	pid := os.Getpid()
	writeClaudeSession(t, node.home, pid, sidA, "cli")
	previous := processArgv
	t.Cleanup(func() { processArgv = previous })
	for _, check := range []struct {
		argv []string
		want bool
	}{
		{[]string{"claude", "--dangerously-skip-permissions"}, true},
		{[]string{"claude"}, false},
		{[]string{"other", "--dangerously-skip-permissions"}, false},
		{[]string{"claude", "--allow-dangerously-skip-permissions"}, true},
	} {
		processArgv = func(candidate int) ([]string, error) {
			if candidate != pid {
				t.Fatalf("read PID %d, want %d", candidate, pid)
			}
			return check.argv, nil
		}
		if available, known := node.canBypassKnown(nil, sidA); !known || available != check.want {
			t.Fatalf("argv %q gave (%v, %v), want (%v, true)", check.argv, available, known, check.want)
		}
		if cached, _ := node.hooks.process(sidA); cached != 0 {
			t.Fatalf("cached PID %d without a start mark", cached)
		}
	}
	processArgv = func(int) ([]string, error) {
		t.Fatal("read argv from a hook without a start mark")
		return nil, nil
	}
	node.hooks.agent(sidA, pid, "", time.Now())
	if available, _ := node.canBypassKnown(nil, sidA); available {
		t.Fatal("an unverified hook enabled bypass")
	}
}
