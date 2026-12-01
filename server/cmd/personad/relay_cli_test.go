package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRelayHelpAndFlags(t *testing.T) {
	if args := os.Getenv("PERSONAD_TEST_RELAY_ARGS"); args != "" {
		os.Args = append([]string{"personad"}, strings.Split(args, "\x1f")...)
		main()
		os.Exit(0)
	}
	home := t.TempDir()
	run := func(args ...string) (string, string, int) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRelayHelpAndFlags$")
		cmd.Env = append(os.Environ(), "PERSONAD_TEST_RELAY_ARGS="+strings.Join(args, "\x1f"), "HOME="+home,
			"PERSONA_HOME="+filepath.Join(home, ".persona"))
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return stdout.String(), stderr.String(), code
	}

	const wantUsage = "usage: personad relay [config]"
	for _, args := range [][]string{
		{"relay", "-h"},
		{"relay", "--help"},
		{"relay", "-help"},
		{"relay", "help"},
	} {
		out, errOut, code := run(args...)
		if code != 0 || out != wantUsage+"\n" || errOut != "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit 0 and %q on stdout", args, code, out, errOut, wantUsage+"\n")
		}
	}
	for _, args := range [][]string{
		{"relay", "--listen=:18670"},
		{"relay", "--bogus"},
	} {
		out, errOut, code := run(args...)
		if code != 2 || out != "" || strings.TrimSpace(errOut) != wantUsage {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit 2 and %q on stderr", args, code, out, errOut, wantUsage)
		}
	}
	entries, _ := os.ReadDir(home)
	for _, e := range entries {
		if e.Name() != ".cache" && e.Name() != ".config" {
			t.Errorf("relay CLI check wrote %s in HOME", e.Name())
		}
	}
}
