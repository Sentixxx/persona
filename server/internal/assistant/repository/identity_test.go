package repository

import (
	"encoding/json"
	"os"
	"testing"
)

func TestParseRemote(t *testing.T) {
	for _, tc := range []struct{ remote, provider, instance, path string }{
		{"https://GitHub.com/Example/Project.git/", "", "https://github.com", "example/project"},
		{"git@code.example.com:Example/Project.git", "github", "https://code.example.com", "example/project"},
		{"ssh://git@code.example.com:22/example/project.git", "github", "https://code.example.com", "example/project"},
		{"https://code.example.com:8443/team/project.git", "github", "https://code.example.com:8443", "team/project"},
		{"git@code.example.com:group/subgroup/project.git", "gitlab", "https://code.example.com", "group/subgroup/project"},
		{"https://gitlab.com/group/subgroup/project", "", "https://gitlab.com", "group/subgroup/project"},
		{"ssh://git@code.example.com/group/sub/project", "gitlab", "https://code.example.com", "group/sub/project"},
	} {
		t.Run(tc.remote, func(t *testing.T) {
			got, err := Parse(tc.remote, tc.provider)
			if err != nil || got.InstanceURL != tc.instance || got.Path != tc.path || got.CanonicalURL != tc.instance+"/"+tc.path {
				t.Fatalf("Parse: %+v, %v", got, err)
			}
		})
	}
}

func TestRejectUnsafeOrAmbiguousRemote(t *testing.T) {
	for _, remote := range []string{
		"file:///etc/passwd", "git://github.com/example/project",
		"https://user:password@code.example.com/example/project", "https://token@code.example.com/example/project",
		"https://github.com/example/project?token=secret",
		"ssh://user:password@code.example.com/example/project", "ssh://other@code.example.com/example/project",
		"git@code.example.com:example/../project", "https://github.com/example/%2e%2e/project",
		"https://github.com/example/project/extra", "https://github.com/example//project",
		"https://github.com./example/project", "https://github.com:80/example/project",
		"ssh://git@code.example.com:2222/example/project", "https://github.com/example/project\n",
		"https://github.com/example/project.git.git", "https://[fe80::1%25eth0]/example/project",
	} {
		if got, err := Parse(remote, "github"); err == nil {
			t.Errorf("accepted %q: %+v", remote, got)
		}
	}
	if _, err := Parse("https://code.example.com/group/project", ""); err == nil {
		t.Fatal("a custom instance needs an explicit provider, not a guessed API")
	}
	if _, err := Parse("https://github.com/example/project", "gitlab"); err == nil {
		t.Fatal("a known provider cannot be relabeled")
	}
}

func TestParseReference(t *testing.T) {
	for _, tc := range []struct{ remote, canonical string }{
		{"https://Code.Example.test:443/Team/Sub/Project.GIT/", "https://code.example.test/Team/Sub/Project"},
		{"git@" + "CODE.EXAMPLE.TEST:Team/Sub/Project.git", "https://code.example.test/Team/Sub/Project"},
		{"git@" + "code.example.test:/Team/Sub/Project.git", "https://code.example.test/Team/Sub/Project"},
		{"ssh://git@code.example.test:22/Team/Sub/Project", "https://code.example.test/Team/Sub/Project"},
		{"ssh://git@code.example.test:2222/Team/Sub/Project.git", "https://code.example.test/Team/Sub/Project"},
		{"git@[2001:db8::4]:Team/Project.git", "https://[2001:db8::4]/Team/Project"},
		{"ssh://git@[2001:db8::4]:2222/Team/Project.git", "https://[2001:db8::4]/Team/Project"},
		{"https://192.0.2.1/Team/Project", "https://192.0.2.1/Team/Project"},
		{"https://code.example.test:8443/Team/Sub/Project", "https://code.example.test:8443/Team/Sub/Project"},
		{"https://code.example.test/Project", "https://code.example.test/Project"},
		{"ssh://git@" + "ssh.github.com:443/Team/Project.git", "https://github.com/team/project"},
	} {
		t.Run(tc.remote, func(t *testing.T) {
			got, err := ParseReference(tc.remote)
			if err != nil || got.Provider != ReferenceProvider || got.CanonicalURL != tc.canonical ||
				got.InstanceURL+"/"+got.Path != tc.canonical {
				t.Fatalf("ParseReference: %+v, %v", got, err)
			}
			again, err := ParseReference(got.CanonicalURL)
			if err != nil || again != got {
				t.Fatalf("canonical root does not round-trip: %+v, %v", again, err)
			}
		})
	}
}

func TestRejectUnsafeReference(t *testing.T) {
	for _, remote := range []string{
		"http://code.example.test/Team/Project", "file:///Team/Project",
		"https://user@code.example.test/Team/Project", "https://code.example.test/Team/Project?%74oken=secret",
		"ssh://git:password@code.example.test/Team/Project", "ssh://other@code.example.test/Team/Project",
		"ssh://git@code.example.test/Team/Project?token=secret", "git@" + "code.example.test:Team/Project#readme",
		"ssh://git@code.example.test:65536/Team/Project", "https://code.example.test:/Team/Project",
		"https://[code.example.test]/Team/Project", "https://code..example.test/Team/Project",
		"https://999.999.999.999/Team/Project", "https://0xc0000201/Team/Project",
		"https://code.example.test/", "https://code.example.test/Team/%2e%2e/Project",
		"https://code.example.test/Team%2FProject", "https://code.example.test/Team//Project",
		"https://code.example.test/Team/Project.git.git", "https://github.com/team/project/pull/1",
		"https://api.github.com/repos/team/project",
		"https://code.example.test/Team/Project/-/merge_requests/1",
	} {
		t.Run(remote, func(t *testing.T) {
			if got, err := ParseReference(remote); err != ErrRemote {
				t.Fatalf("expected an invalid remote, got %+v, %v", got, err)
			}
		})
	}
}

func TestValidAgentCheckURL(t *testing.T) {
	for _, raw := range []string{"https://checks.example.test/runs/7?view=summary#result", "http://checks.example.test:8080/check"} {
		if !ValidAgentCheckURL(raw) {
			t.Errorf("rejected %q", raw)
		}
	}
	for _, raw := range []string{
		"", "javascript:alert(1)", "//checks.example.test", "https:///check", "https://checks.example.test:65536/check", "https://[example.test]/check",
		"https://user:password@checks.example.test/runs/7", "https://checks.example.test?%74oken=secret",
		"https://checks.example.test?X-Amz-Signature=secret", "https://checks.example.test#access_token=secret",
		"https://checks.example.test/one two", "https://checks.example.test/one\\two",
	} {
		if ValidAgentCheckURL(raw) {
			t.Errorf("accepted %q", raw)
		}
	}
}

// Both parsers consume this contract so local preview cannot drift from save.
// Prefix + URL keeps Git transport users separate from email-like fixture text.
func TestSharedRemoteFixtures(t *testing.T) {
	raw, err := os.ReadFile("../../../../spec/fixtures/repository-remotes.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Valid []struct {
			URL, Provider, Prefix string
			Identity              Identity
		}
		Invalid []struct{ URL, Provider, Prefix string }
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixtures.Valid {
		tc.URL = tc.Prefix + tc.URL
		t.Run(tc.URL, func(t *testing.T) {
			got, err := Parse(tc.URL, tc.Provider)
			if err != nil || got != tc.Identity {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.Identity)
			}
			again, err := Parse(got.CanonicalURL, got.Provider)
			if err != nil || again != got {
				t.Fatalf("not idempotent: %+v, %v", again, err)
			}
		})
	}
	for _, tc := range fixtures.Invalid {
		tc.URL = tc.Prefix + tc.URL
		t.Run(tc.URL, func(t *testing.T) {
			if got, err := Parse(tc.URL, tc.Provider); err == nil {
				t.Fatalf("accepted unsafe/ambiguous input: %+v", got)
			}
		})
	}
}
