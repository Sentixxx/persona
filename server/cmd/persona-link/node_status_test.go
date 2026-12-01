package main

import (
	"errors"
	"testing"
)

func TestNodeStatusRefusesInvalidArgs(t *testing.T) {
	f := newFakeEnv(t)
	compatSeed(t, f.nodeUnitPath(), nodeUnitFile(f.personadBin(), f.nodeLog()))
	compatSeed(t, f.personadBin(), "daemon")
	for _, args := range [][]string{
		{"status", "--bogus"},
		{"status", "extra"},
		{"status", "--json", "--bogus"},
	} {
		f.out.Reset()
		f.calls = nil
		err := nodeCmd(f.env, args)
		if !errors.Is(err, errUsage) {
			t.Fatalf("%q: got err %v, want errUsage", args, err)
		}
		if f.out.Len() != 0 || len(f.calls) != 0 {
			t.Fatalf("%q: unexpected output %q or calls %q", args, f.out.String(), f.calls)
		}
	}
	if err := nodeCmd(f.env, []string{"status", "--json"}); err != nil {
		t.Fatalf("status --json: %v", err)
	}
}
