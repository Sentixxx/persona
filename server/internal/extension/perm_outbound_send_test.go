package extension

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func outboundSendLine(lines []PermissionLine) (PermissionLine, bool) {
	i := slices.IndexFunc(lines, func(l PermissionLine) bool { return l.Key == "outbound_send" })
	if i < 0 {
		return PermissionLine{}, false
	}
	return lines[i], true
}

func TestOutboundSendIsDisclosedOnInstallAndUpgrade(t *testing.T) {
	plain := withConnectors(t, map[string]any{"id": "examplechat", "name": "Example Chat", "capabilities": []any{"status"}})
	withCap := withConnectors(t,
		map[string]any{"id": "examplechat", "name": "Example Chat", "capabilities": []any{"status", "outbound_send"}},
		map[string]any{"id": "examplemail", "name": "Example Mail", "capabilities": []any{"status"}},
	)
	both := withConnectors(t,
		map[string]any{"id": "examplechat", "name": "Example Chat", "capabilities": []any{"status", "outbound_send"}},
		map[string]any{"id": "examplemail", "name": "Example Mail", "capabilities": []any{"status", "outbound_send"}},
	)
	installed := func(x *Manifest) *Extension {
		return &Extension{Record: Record{Granted: x.Permissions, GrantedDigest: Digest(x)}, Manifest: x, Full: x}
	}

	if _, ok := outboundSendLine(Explain(plain)); ok {
		t.Fatalf("unexpected outbound_send disclosure on plain connector: %+v", Explain(plain))
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		line, ok := outboundSendLine(ExplainIn(lang, withCap))
		if !ok || line.Title == "" || !strings.Contains(line.Detail, "Example Chat") ||
			strings.Contains(line.Detail, "Example Mail") ||
			strings.Contains(line.Title+line.Detail, "extension-permissions.") ||
			strings.Contains(line.Detail, "{names}") {
			t.Errorf("%s install line: %+v", lang, line)
		}
	}

	// Upgrading to add outbound_send requires fresh consent and changes the consent digest.
	added, ok := outboundSendLine(Added(plain, withCap))
	if !ok || !strings.Contains(added.Detail, "Example Chat") ||
		added.Title != i18n.T(i18n.Default, "extension-permissions.outbound_send_more_title") {
		t.Fatalf("added line = %+v, ok=%v", added, ok)
	}
	if !MorePermissions(installed(plain), withCap) || Digest(plain) == Digest(withCap) {
		t.Fatal("adding outbound_send on upgrade must require consent and change digest")
	}
	if Added(withCap, withCap) != nil || MorePermissions(installed(withCap), withCap) {
		t.Fatal("keeping outbound_send should not ask again")
	}
	if _, ok := outboundSendLine(Added(withCap, plain)); ok || MorePermissions(installed(withCap), plain) {
		t.Fatal("removing outbound_send should not ask again")
	}

	// Adding a second outbound_send connector discloses only the new one; digest is order-independent.
	second, ok := outboundSendLine(Added(withCap, both))
	if !ok || !strings.Contains(second.Detail, "Example Mail") || strings.Contains(second.Detail, "Example Chat") ||
		!MorePermissions(installed(withCap), both) {
		t.Fatalf("second connector added = %+v", Added(withCap, both))
	}
	swapped := withConnectors(t,
		map[string]any{"id": "examplemail", "name": "Example Mail", "capabilities": []any{"status", "outbound_send"}},
		map[string]any{"id": "examplechat", "name": "Example Chat", "capabilities": []any{"status", "outbound_send"}},
	)
	if Digest(both) != Digest(swapped) {
		t.Fatal("digest must not depend on connector order")
	}
	// Existing manifests without outbound_send keep their original digest (omitempty).
	orig := mustParse(t)([]byte(exampleManifest))
	if len(outboundSenderIDs(orig)) != 0 {
		t.Fatalf("expected no outbound_senders on exampleManifest, got %v", outboundSenderIDs(orig))
	}
}
