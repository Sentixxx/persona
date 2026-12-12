package update

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPruneStaleDeployedCommits(t *testing.T) {
	dir := t.TempDir()
	oldSHA := "1111111111111111111111111111111111111111"
	curSHA := "2222222222222222222222222222222222222222"
	stale := filepath.Join(dir, "stale.txt")
	matching := filepath.Join(dir, "matching.txt")
	other := filepath.Join(dir, "other.txt")
	malformed := filepath.Join(dir, "malformed.txt")
	target := filepath.Join(dir, "target.txt")
	link := filepath.Join(dir, "link.txt")
	for path, body := range map[string]string{
		stale:     DeployedCommitsHeader + "\n# repo: example/persona\n" + oldSHA + " fix: old (#1)\n",
		matching:  DeployedCommitsHeader + "\n# repo: example/persona\n" + curSHA + " fix: current (#2)\n",
		other:     "not a deployed commits manifest\n",
		malformed: DeployedCommitsHeader + "\n" + oldSHA + " missing repo\n",
		target:    DeployedCommitsHeader + "\n# repo: example/persona\n" + oldSHA + " fix: linked (#1)\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	paths := []string{stale, stale, matching, other, malformed, link, filepath.Join(dir, "missing.txt")}

	// Unknown or too-short head must not remove anything.
	if removed, err := PruneStaleDeployedCommits(paths, "short"); err != nil || len(removed) != 0 {
		t.Fatalf("short head: removed=%v err=%v", removed, err)
	}
	removed, err := PruneStaleDeployedCommits(paths, curSHA)
	if err != nil {
		t.Fatalf("PruneStaleDeployedCommits: %v", err)
	}
	if len(removed) != 1 || removed[0] != stale {
		t.Fatalf("removed = %v, want [%s]", removed, stale)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale file still present: %v", err)
	}
	for _, keep := range []string{matching, other, malformed, target, link} {
		if _, err := os.Lstat(keep); err != nil {
			t.Fatalf("expected %s to remain: %v", filepath.Base(keep), err)
		}
	}
}
