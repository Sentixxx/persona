package repositorywire

import (
	"strings"
	"testing"
)

func TestCanonicalGitOrigin(t *testing.T) {
	equivalent := []string{
		"github.com/example/project",
		"github.com/example/project.git",
		"github.com/example/project.GIT/",
		"GitHub.com/Example/Project",
		"https://github.com/example/project",
		"https://github.com/example/project.git",
		"https://github.com:443/example/project.git/",
		"https://credential:password" + "@github.com/example/project.git",
		"https://www.github.com/Example/Project",
		"http://github.com:80/example/project.git",
		"git://github.com:9418/example/project.git",
		"git@" + "github.com:example/project",
		"git@" + "github.com:example/project.git",
		"git@" + "github.com:/Example/Project.git",
		"ssh://git@" + "github.com/example/project.git",
		"ssh://git@" + "github.com:22/example/project.git",
		"ssh://git@" + "ssh.github.com:443/example/project.git",
	}
	for _, raw := range equivalent {
		got := CanonicalGitOrigin(raw)
		if got != "github.com/example/project" {
			t.Errorf("CanonicalGitOrigin(%q) = %q, want %q", raw, got, "github.com/example/project")
		}
		if again := CanonicalGitOrigin(got); again != got {
			t.Errorf("CanonicalGitOrigin(%q) not idempotent: %q", got, again)
		}
	}

	shortHost := []string{
		"git@" + "buildbox:team/app.git",
		"git@" + "buildbox:team/app",
		"ssh://git@" + "buildbox/team/app.git",
		"ssh://git@" + "buildbox:22/team/app.git",
		"https://buildbox/team/app.git",
		"buildbox/team/app",
		"buildbox/team/app.git",
	}
	for _, raw := range shortHost {
		got := CanonicalGitOrigin(raw)
		if got != "buildbox/team/app" {
			t.Errorf("CanonicalGitOrigin(%q) = %q, want %q", raw, got, "buildbox/team/app")
		}
		if again := CanonicalGitOrigin(got); again != got {
			t.Errorf("CanonicalGitOrigin(%q) not idempotent: %q", got, again)
		}
	}

	customPort := []string{
		"ssh://git@example.com:2222/team/app.git",
		"example.com:2222/team/app",
		"example.com:2222/team/app.git",
	}
	for _, raw := range customPort {
		if got := CanonicalGitOrigin(raw); got != "example.com:2222/team/app" {
			t.Errorf("CanonicalGitOrigin(%q) = %q, want %q", raw, got, "example.com:2222/team/app")
		}
	}

	shortPort := []string{
		"ssh://git@" + "buildbox:2222/team/app.git",
		"buildbox:2222/team/app",
		"buildbox:2222/team/app.git",
	}
	for _, raw := range shortPort {
		if got := CanonicalGitOrigin(raw); got != "buildbox:2222/team/app" {
			t.Errorf("CanonicalGitOrigin(%q) = %q, want %q", raw, got, "buildbox:2222/team/app")
		}
	}

	ipv6 := []string{
		"git@[2001:db8::4]:team/app.git",
		"https://[2001:db8::4]/team/app.git",
		"[2001:db8::4]/team/app",
	}
	for _, raw := range ipv6 {
		if got := CanonicalGitOrigin(raw); got != "[2001:db8::4]/team/app" {
			t.Errorf("CanonicalGitOrigin(%q) = %q, want %q", raw, got, "[2001:db8::4]/team/app")
		}
	}

	alice := CanonicalGitOrigin("alice@example.com:app.git")
	bob := CanonicalGitOrigin("bob@example.com:app.git")
	if alice == "" || alice == bob || strings.Contains(alice, "alice") {
		t.Fatalf("custom SSH accounts: alice=%q bob=%q", alice, bob)
	}
	if again := CanonicalGitOrigin(alice); again != alice {
		t.Fatalf("account-prefixed origin did not round-trip: %q -> %q", alice, again)
	}
	shortAccount := CanonicalGitOrigin("alice@" + "buildbox:app.git")
	if shortAccount == "" || CanonicalGitOrigin(shortAccount) != shortAccount {
		t.Fatalf("short-host account origin did not round-trip: %q", shortAccount)
	}

	for _, invalid := range []string{
		"",
		"/work/app",
		"./work/app",
		"../origin.git",
		"~/work/app",
		"origin.git",
		"file:/tmp/origin.git",
		"file:///tmp/origin.git",
		"ext::command",
		"https://example.com/team/app?token=secret",
		"https://example.com/team/app#secret",
		"https://example.com/team/../app",
		"https://example.com/team/app\n",
		"C:/work/app",
	} {
		if got := CanonicalGitOrigin(invalid); got != "" {
			t.Errorf("CanonicalGitOrigin(%q) = %q, want empty", invalid, got)
		}
	}
}
