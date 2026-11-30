package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ageLauncherCache moves the cached read d into the past, as if that much time had gone by since it.
func ageLauncherCache(d time.Duration) {
	launcherCache.Lock()
	launcherCache.at = launcherCache.at.Add(-d)
	launcherCache.rcAt = launcherCache.rcAt.Add(-d)
	launcherCache.rcChecked = launcherCache.rcChecked.Add(-d)
	launcherCache.Unlock()
}

// The login shell is read again only after launcherListTTL, or once an edit to a startup file it reads is seen (within
// launcherRCCheck); a failed read keeps the last list for launcherRetry (#19132).
func TestLauncherListKeptUntilTheShellSetupChanges(t *testing.T) {
	saveAndRestoreNodeLauncherState(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", "")
	zshrc := filepath.Join(home, ".zshrc")
	if err := os.WriteFile(zshrc, []byte("alias a=claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	scans := 0
	var fail error
	scanLaunchersFunc = func(context.Context) ([]byte, error) {
		scans++
		return fakeLauncherScanOutput("work"), fail
	}
	invalidateLauncherCache()
	n := &Node{home: home}
	read := func(want int, what string) {
		t.Helper()
		if _, err := n.launchers(context.Background()); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if scans != want {
			t.Fatalf("%s: %d shell reads, want %d", what, scans, want)
		}
	}

	read(1, "first ask")
	read(1, "asked again at once")
	ageLauncherCache(5 * time.Minute)
	read(1, "five minutes later, startup files unchanged")

	if err := os.WriteFile(zshrc, []byte("alias a=claude\nalias b=claude --model x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	read(1, "the edit is looked for at most once a launcherRCCheck")
	ageLauncherCache(launcherRCCheck)
	read(2, "an edited ~/.zshrc")

	ageLauncherCache(launcherListTTL)
	read(3, "past launcherListTTL")

	fail = errors.New("the shell hung")
	ageLauncherCache(launcherListTTL)
	read(4, "a failing shell")
	read(4, "the last list is kept after a failure")
	ageLauncherCache(launcherRetry)
	read(5, "a failed read is tried again after launcherRetry")
}
