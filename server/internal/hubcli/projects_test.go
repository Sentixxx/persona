package hubcli

import (
	"bytes"
	"strings"
	"testing"
)

func TestProjectsSortAllArguments(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"sort-all", "--help"}} {
		var out bytes.Buffer
		if err := Projects(t.Context(), args, &out); err != nil || !strings.Contains(out.String(), "projects sort-all [--dry-run]") {
			t.Fatalf("%v: %s (%v)", args, &out, err)
		}
	}
	for _, args := range [][]string{nil, {"sort-all", "extra"}, {"sort-all", "--unknown"}} {
		var out bytes.Buffer
		if err := Projects(t.Context(), args, &out); err == nil {
			t.Fatalf("accepted invalid args: %v", args)
		}
	}
}
