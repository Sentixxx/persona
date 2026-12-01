package sandbox

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestClampOOMScoreAdj(t *testing.T) {
	cases := []struct {
		in, want int
	}{
		{-1000, 0},
		{-1, 0},
		{0, 0},
		{1, 1},
		{500, 500},
		{1000, 1000},
		{2500, 1000},
	}
	for _, tc := range cases {
		if got := ClampOOMScoreAdj(tc.in); got != tc.want {
			t.Errorf("ClampOOMScoreAdj(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestLinuxCommandLineWithOOMScoreAdj(t *testing.T) {
	plan := Plan{
		ID: "notes", Command: "/x/pkg/bin/notes", Args: []string{"serve"},
		Pkg: "/x/pkg", Data: "/x/data", Run: "/x/run",
		ProxySocket: "/x/run/proxy.sock", Self: "/usr/local/bin/personad",
		MemoryMB: 512, CPUPercent: 50, OOMScoreAdj: 500,
		Env: []string{"XDG_RUNTIME_DIR=/run/user/1"},
	}

	name, args, _ := Linux("/usr/bin/bwrap", plan)
	if name != "/usr/local/bin/personad" {
		t.Fatalf("without scope: name = %q, want personad wrapper", name)
	}
	wantPrefix := []string{RunCommand, "--oom-score-adj", "500", "--", "/usr/bin/bwrap"}
	if len(args) < len(wantPrefix) || !slices.Equal(args[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("without scope: args prefix = %v, want %v", args[:min(len(args), len(wantPrefix))], wantPrefix)
	}

	plan.Scope = true
	name, args, _ = Linux("/usr/bin/bwrap", plan)
	line := strings.Join(args, " ")
	if name != "systemd-run" || !strings.Contains(line, "-- /usr/local/bin/personad "+RunCommand+" --oom-score-adj 500 -- /usr/bin/bwrap") {
		t.Fatalf("with scope: %s %s", name, line)
	}

	// Negative or zero disables the pre-exec wrapper, keeping the legacy command line intact.
	plan.Scope = false
	plan.OOMScoreAdj = -10
	name, args, _ = Linux("/usr/bin/bwrap", plan)
	if name != "/usr/bin/bwrap" || slices.Contains(args, "--oom-score-adj") {
		t.Fatalf("disabled oom_score_adj: %s %v", name, args)
	}
}

func TestApplySelfOOMScoreAdjAndDegrade(t *testing.T) {
	if runtime.GOOS != "linux" {
		if err := ApplySelfOOMScoreAdj(0); err != nil {
			t.Fatalf("non-linux ApplySelfOOMScoreAdj(0) = %v, want nil", err)
		}
		if err := ApplySelfOOMScoreAdj(500); err != ErrOOMUnsupported {
			t.Fatalf("non-linux ApplySelfOOMScoreAdj(500) = %v, want ErrOOMUnsupported", err)
		}
		return
	}

	// 1. Raises a lower score to target.
	dir := t.TempDir()
	fake := filepath.Join(dir, "oom_score_adj")
	if err := os.WriteFile(fake, []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := procSelfOOMScoreAdj
	procSelfOOMScoreAdj = fake
	t.Cleanup(func() { procSelfOOMScoreAdj = old })

	if err := ApplySelfOOMScoreAdj(500); err != nil {
		t.Fatalf("raise 0->500: %v", err)
	}
	got, err := os.ReadFile(fake)
	if err != nil || strings.TrimSpace(string(got)) != "500" {
		t.Fatalf("file = %q (%v), want 500", string(got), err)
	}

	// 2. Does not lower an already higher score (avoids unnecessary EACCES in unprivileged containers).
	if err := os.WriteFile(fake, []byte("700\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := ApplySelfOOMScoreAdj(500); err != nil {
		t.Fatalf("already higher 700>=500 should skip write, got err: %v", err)
	}

	// 3. Returns error cleanly on unwritable/missing procfs file so caller logs and degrades safely.
	procSelfOOMScoreAdj = filepath.Join(dir, "nonexistent", "oom_score_adj")
	if err := ApplySelfOOMScoreAdj(500); err == nil {
		t.Fatal("expected error for missing procfs path")
	}
}

func TestRunOOMScoreAdjValidation(t *testing.T) {
	var stderr bytes.Buffer
	if code := Run([]string{"--oom-score-adj", "bad", "--", "true"}, &stderr); code != 2 {
		t.Fatalf("invalid score exit = %d, want 2 (%s)", code, stderr.String())
	}
	stderr.Reset()
	if code := Run([]string{"--oom-score-adj", "-10", "--", "true"}, &stderr); code != 2 {
		t.Fatalf("negative score exit = %d, want 2 (%s)", code, stderr.String())
	}
	stderr.Reset()
	if code := Run([]string{"--oom-score-adj", "1001", "--", "true"}, &stderr); code != 2 {
		t.Fatalf("overflow score exit = %d, want 2 (%s)", code, stderr.String())
	}
}

func TestLinuxOOMScoreAdjInheritedInsideBwrap(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	sup := Probe()
	if sup.Bwrap == "" {
		t.Skip("no sandbox here: " + sup.Why)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh binary")
	}
	runDir, dataDir := t.TempDir(), t.TempDir()
	px := testProxy(t, "127.0.0.1:1")
	sock := filepath.Join(runDir, "proxy.sock")
	if err := px.ListenUnix("oom-test", sock); err != nil {
		t.Fatal(err)
	}
	plan := Plan{
		ID:          "oom-test",
		Command:     shPath,
		Args:        []string{"-c", "cat /proc/self/oom_score_adj"},
		Pkg:         filepath.Dir(self),
		Data:        dataDir,
		Run:         runDir,
		ProxySocket: sock,
		Self:        self,
		OOMScoreAdj: 500,
	}
	name, args, env := Linux(sup.Bwrap, plan)
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	score, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || score < 500 {
		t.Fatalf("grandchild oom_score_adj inside bwrap = %q (err=%v), want >= 500", strings.TrimSpace(string(out)), err)
	}
}
