package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestGitPROwnershipReadsNodeIdentityAndActualCheckout(t *testing.T) {
	f := newPullFixture(t)
	runPullGit(t, f.local, "switch", "-q", "-c", "fix/login")
	head := strings.TrimSpace(runPullGit(t, f.local, "rev-parse", "HEAD"))
	calls := fakePRGh(t, "", fmt.Sprintf(`{"url":"https://github.com/acme/web/pull/42",
		"author":{"login":"contributor"},"headRefName":"fix/login","headRefOid":%q}`, head))
	args, _ := json.Marshal(map[string]any{"cwd": f.local, "ownership": true})
	raw, err := f.node.gitWrite(context.Background(), methodGitPR, args)
	if err != nil {
		t.Fatal(err)
	}
	out := raw.(map[string]any)
	pr, ok := out["pr"].(map[string]string)
	if !ok || out["viewer"] != "contributor" || out["branch"] != "fix/login" || out["head_oid"] != head ||
		pr["author"] != "contributor" || pr["head"] != "fix/login" || pr["head_oid"] != head ||
		pr["url"] != "https://github.com/acme/web/pull/42" {
		t.Fatal("ownership did not come from node Git/GitHub reads", out)
	}
	if got := calls(); len(got) != 2 || !strings.Contains(got[0], "pr view fix/login") || got[1] != "api user --hostname github.com --jq .login" {
		t.Fatal("ownership read unrelated reviews or skipped identity verification", got)
	}
}

func TestGitPROwnershipFailsWithoutAuthoritativeNodeSources(t *testing.T) {
	for _, kind := range []string{"signed out", "detached"} {
		t.Run(kind, func(t *testing.T) {
			f := newPullFixture(t)
			auth := ""
			if kind == "signed out" {
				auth = "out"
			} else {
				runPullGit(t, f.local, "checkout", "--detach")
			}
			fakePRGh(t, auth)
			if _, err := f.node.gitPROwnership(context.Background(), f.local, ""); err == nil {
				t.Fatal("missing ownership sources were accepted")
			}
		})
	}
}

func TestGitPROwnershipForkURLAndTrackedBranch(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		t.Run(fmt.Sprint(explicit), func(t *testing.T) {
			f := newPullFixture(t)
			runPullGit(t, f.local, "switch", "-q", "-c", "fix/login")
			runPullGit(t, f.local, "remote", "add", "fork", "https://github.com/contributor/web.git")
			runPullGit(t, f.local, "config", "branch.fix/login.remote", "fork")
			head := strings.TrimSpace(runPullGit(t, f.local, "rev-parse", "HEAD"))
			const address = "https://github.com/acme/web/pull/42"
			calls := fakePRGh(t, "", fmt.Sprintf(`{"url":%q,"author":{"login":"contributor"},"headRefName":"fix/login","headRefOid":%q,"headRepository":{"name":"web"},"headRepositoryOwner":{"login":"contributor"}}`, address, head))
			requested := ""
			selector := "contributor:fix/login"
			if explicit {
				requested, selector = address, address
			}
			args, _ := json.Marshal(map[string]any{"cwd": f.local, "ownership": true, "pr_url": requested})
			if _, err := f.node.gitWrite(t.Context(), methodGitPR, args); err != nil {
				t.Fatal(err)
			}
			if got := calls(); len(got) != 2 || !strings.Contains(got[0], "pr view "+selector+" --json") {
				t.Fatal(got)
			}
		})
	}
}

func TestGitPROwnershipRejectsUnrelatedForkHeadRepository(t *testing.T) {
	f := newPullFixture(t)
	fakePRGh(t, "", `{"url":"https://github.com/acme/web/pull/42","headRepository":{"name":"other"},"headRepositoryOwner":{"login":"stranger"}}`)
	if _, err := f.node.gitPROwnership(t.Context(), f.local, "https://github.com/acme/web/pull/42"); err == nil || !strings.Contains(err.Error(), "head repository") {
		t.Fatal(err)
	}
}

func TestGitPRForkBranchLookupFallsBackToForkOwner(t *testing.T) {
	f := newPullFixture(t)
	runPullGit(t, f.local, "remote", "set-url", "origin", "https://github.com/acme/web.git")
	runPullGit(t, f.local, "remote", "add", "fork", "https://github.com/contributor/web.git")
	runPullGit(t, f.local, "config", "branch.fix/login.remote", "origin")
	calls := fakePRGh(t, "")
	path, _ := ghLookPath()
	script, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	script = []byte(strings.Replace(string(script), `if [ "$3" = lonely ];`, `if [ "$3" = acme:fix/login ]; then echo 'no pull requests found for branch' >&2; exit 1; fi
 if [ "$3" = lonely ];`, 1))
	if err := os.WriteFile(path, script, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := ghBranchPR(t.Context(), f.local, "fix/login", "url"); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) != 2 || !strings.Contains(got[0], "acme:fix/login") || !strings.Contains(got[1], "contributor:fix/login") {
		t.Fatal(got)
	}
}
