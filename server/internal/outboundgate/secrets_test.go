package outboundgate

import (
	"strings"
	"testing"
)

// Fixtures are assembled at run time so the repository holds no string a secret scanner would flag.
func TestScanSecrets(t *testing.T) {
	rep := strings.Repeat
	cases := []struct {
		name    string
		payload string
		want    SecretKind
	}{
		{"rsa key", "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIE...\n-----END RSA PRIVATE KEY-----", SecretPrivateKey},
		{"openssh key", "-----BEGIN OPENSSH " + "PRIVATE KEY-----", SecretPrivateKey},
		{"pkcs8 key in json", `{"body":"-----BEGIN ` + `PRIVATE KEY-----\nabc"}`, SecretPrivateKey},
		{"encrypted key", "-----BEGIN ENCRYPTED " + "PRIVATE KEY-----", SecretPrivateKey},
		{"ghp", "token " + "ghp_" + rep("aB3", 12), SecretGitHubToken},
		{"gho", "gho_" + rep("Zz9", 12), SecretGitHubToken},
		{"fine grained", "github_pat_" + rep("A1_", 20), SecretGitHubToken},
		{"sk key", "use sk-" + rep("x9Y", 12), SecretAPIKey},
		{"sk proj key", "sk-proj-" + rep("Ab3", 12), SecretAPIKey},
		{"aws", "id=AKIA" + rep("Q", 16), SecretAWSKey},
		{"aws session", "ASIA" + rep("7", 16), SecretAWSKey},
		{"bearer header", "Authorization: Bearer " + rep("abc123", 6), SecretBearer},
		{"bearer json", `{"headers":{"authorization":"Bearer ` + rep("t0k", 10) + `"}}`, SecretBearer},
		{"escaped bearer header", `{"headers":{"\u0041uthorizatio\u006e":"Beare\u0072\u0020` + rep("s8q", 10) + `"}}`, SecretBearer},
		{"repeated escaped header", `{"headers":{"\u0041uthorization":"Bearer ` + rep("s8q", 10) + `","Authorization":"Basic example"}}`, SecretBearer},
		{"header array", `{"headers":{"Authorization":["Basic example","Bearer ` + rep("s8q", 10) + `"]}}`, SecretBearer},
		{"escaped header array", `{"headers":{"\u0041uthorization":["Basic example","Beare\u0072\u0020` + rep("s8q", 10) + `"],"Authorization":[]}}`, SecretBearer},
		{"json escape hides nothing", `{"k":"ghp_` + rep("aB3", 12) + `"}`, SecretGitHubToken},
	}
	for _, c := range cases {
		got, ok := ScanSecrets(c.payload, nil)
		if !ok || got != c.want {
			t.Errorf("%s: got %q %v, want %q", c.name, got, ok, c.want)
		}
	}
}

func TestScanSecretsLeavesProseAlone(t *testing.T) {
	clean := []string{
		"",
		"Fixed the flaky test; see the PR description.",
		"Use a Bearer token in the Authorization header (see docs).",
		"Authorization: Bearer <token>",
		"the sk-learn package and ghp_ prefixes are documented",
		"AKIA is the prefix of an AWS access key id",
		"-----BEGIN PUBLIC KEY-----",
		"-----BEGIN CERTIFICATE-----",
		`{"title":"Add retry","body":"Retries twice"}`,
		"commit 0123456789abcdef0123456789abcdef01234567",
	}
	for _, p := range clean {
		if kind, ok := ScanSecrets(p, nil); ok {
			t.Errorf("%q flagged as %s", p, kind)
		}
	}
}

func TestScanKnownSecrets(t *testing.T) {
	known := []string{"hub-" + strings.Repeat("s3cr", 4)}
	if k, ok := ScanSecrets("prefix "+known[0]+" suffix", known); !ok || k != SecretKnown {
		t.Fatalf("raw: %q %v", k, ok)
	}
	// A known value split by a JSON escape is found once decoded.
	esc := `{"x":"hub\u002d` + strings.Repeat("s3cr", 4) + `"}`
	if strings.Contains(esc, known[0]) {
		t.Fatal("fixture is not escaped")
	}
	if k, ok := ScanSecrets(esc, known); !ok || k != SecretKnown {
		t.Fatalf("escaped: %q %v", k, ok)
	}
	if _, ok := ScanSecrets("nothing here", known); ok {
		t.Fatal("false positive")
	}
	for _, token := range []string{"x", strings.Repeat("t7", 4), known[0], " leading space ", "ordinary"} {
		for _, payload := range []string{"prefix" + token + "suffix", "前" + token + "后", "(" + token + ")"} {
			if k, ok := ScanSecrets(payload, []string{token}); !ok || k != SecretKnown {
				t.Errorf("configured credential of length %d: %q %v", len(token), k, ok)
			}
		}
	}
	if _, ok := ScanSecrets("nothing here", []string{""}); ok {
		t.Fatal("empty inventory entry matched")
	}
	if _, ok := ScanSecrets(`{"Authorization":"Basic sample"}`, []string{"Authorization: Basic"}); ok {
		t.Fatal("a reconstructed header matched a literal secret")
	}
}
