package assistant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/knowledge/knowledgetest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The assistant's kb tools (tools_apps.go): that kb_get applies the component's bounds on what it hands the model
// (#7316; what FoldPeople and FitKBGet themselves answer is tested in internal/assistant/knowledge, kb_get_fit_test.go),
// and what the tools say of the project tree, a project's review state and sensitive documents. What the knowledge
// base does underneath is the component's (#22701).

func TestKBGetFoldsALargeProjectsPeople(t *testing.T) {
	service := newKBService(t, newFakeHub())
	knowledgetest.KBGetFoldsALargeProjectsPeople(t, kbEng(t, service), func(args any) (string, error) { return runTool(service, "c1", "kb_get", args) })
}

func TestKBGetLeavesASmallProjectAsItWas(t *testing.T) {
	service := newKBService(t, newFakeHub())
	knowledgetest.KBGetLeavesASmallProjectAsItWas(t, kbEng(t, service), func(args any) (string, error) { return runTool(service, "c1", "kb_get", args) })
}

func TestKBGetCutsAResultPastTheCeiling(t *testing.T) {
	service := newKBService(t, newFakeHub())
	knowledgetest.KBGetCutsAResultPastTheCeiling(t, kbEng(t, service), func(args any) (string, error) { return runTool(service, "c1", "kb_get", args) })
}

func TestGoldenKBGetLines(t *testing.T) {
	golden(t, "kb_get_people", prompts.RenderKBGetPeople(prompts.KBGetPeople{Shown: 20, Total: 3708,
		Meta: "/home/me/.persona/data/projects/sample-project/meta.json"}))
	golden(t, "kb_get_cut", prompts.RenderKBGetCut(prompts.KBGetCut{Chars: 58231, Tokens: 29116,
		Path: "/home/me/.persona/data/chats/lark-sample"}))
}

// kb_update says where a project now sits in the tree and how to undo the change, and kb_get lists its children: the
// tools hand on what ProjectTreeSaved and ProjectTreeText say (the tree is the component's,
// TestKBProjectTreeHTTPAndTools there).
func TestKBProjectTreeTools(t *testing.T) {
	s := newKBService(t, newFakeHub())
	tool := func(name, raw string) string {
		t.Helper()
		out, err := runTool(s, "example", name, json.RawMessage(raw))
		if err != nil {
			t.Fatalf("%s %s: %v", name, raw, err)
		}
		return out
	}
	for _, name := range []string{"Garden app", "Seeds"} {
		tool("kb_update", `{"kind":"projects","id":"`+name+`","goal":"x"}`)
	}
	out := tool("kb_update", `{"kind":"projects","id":"Seeds","parent":"Garden app"}`)
	if !strings.Contains(out, "Saved projects/seeds.") || !strings.Contains(out, "Now under Garden app (garden-app), level 2.") ||
		!strings.Contains(out, `To undo, if the user asks: kb_update {"id":"seeds","kind":"projects","parent":""}`) {
		t.Fatalf("kb_update said: %s", out)
	}
	if out := tool("kb_update", `{"kind":"projects","id":"seeds","milestone":{"title":"Beta out","target":"2026-12-15"}}`); !strings.Contains(out, "Beta out [open]") || !strings.Contains(out, `"milestones":[]`) {
		t.Fatalf("milestone said: %s", out)
	}
	if got := tool("kb_get", `{"kind":"projects","id":"garden-app"}`); !strings.Contains(got, "- child: seeds · Seeds [active]") {
		t.Fatalf("kb_get: %s", got)
	}
}

func TestKBToolsHideOperationReplayMetadata(t *testing.T) {
	service := newKBService(t, newFakeHub())
	store := kbEng(t, service).Store
	if err := store.PutChat(&kb.Chat{ID: "related", Name: "Related chat"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutProject(&kb.Project{Slug: "source", Name: "Source"}); err != nil {
		t.Fatal(err)
	}
	const marker, opID = "_kb_applied_ops", "private-metadata"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(opID)))
	assertPublic := func(result string) {
		t.Helper()
		for _, token := range []string{marker, opID, digest, "kb-op:"} {
			if strings.Contains(result, token) {
				t.Fatalf("internal replay metadata in result: %s", result)
			}
		}
	}
	tool := func(name, args string) string {
		t.Helper()
		result, err := runTool(service, "example", name, json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return result
	}
	assertPublic(tool("kb_update", `{"kind":"projects","id":"source","name":"Orchard search","log":"Orchard log","chats":["related"],"op_id":"private-metadata"}`))
	assertPublic(tool("kb_update", `{"kind":"projects","id":"source","milestone":{"title":"Ordinary milestone"}}`))
	assertPublic(tool("kb_update", `{"kind":"chats","id":"related","name":"Ordinary name"}`))
	for _, entity := range []struct{ kind, id, expected string }{
		{kb.KindProject, "source", "Ordinary milestone"},
		{kb.KindChat, "related", "Ordinary name"},
	} {
		raw, err := os.ReadFile(store.Path(entity.kind, entity.id, "meta.json"))
		if err != nil || !bytes.Contains(raw, []byte(marker)) {
			t.Fatalf("missing on-disk replay metadata in %s: %s, %v", entity.id, raw, err)
		}
		result := tool("kb_get", fmt.Sprintf(`{"kind":%q,"id":%q}`, entity.kind, entity.id))
		assertPublic(result)
		if !strings.Contains(result, entity.expected) {
			t.Fatalf("ordinary update missing for %s: %s", entity.id, result)
		}
	}
	matches := func(query string) []kb.Match {
		t.Helper()
		w := httptest.NewRecorder()
		service.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/kb/projects/source?q="+url.QueryEscape(query), nil))
		var response struct {
			Matches []kb.Match `json:"matches"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Matches == nil {
			t.Fatalf("HTTP matches for %q: %d %s", query, w.Code, w.Body)
		}
		assertPublic(w.Body.String())
		return response.Matches
	}
	for _, query := range []string{marker, opID, digest, "kb-op:"} {
		result := tool("kb_search", fmt.Sprintf(`{"kind":"projects","query":%q,"messages":false}`, query))
		if strings.Contains(result, "projects/source") || strings.Contains(result, "Orchard") {
			t.Fatalf("MCP search leaked a match for %q: %s", query, result)
		}
		if got := matches(query); len(got) != 0 {
			t.Fatalf("HTTP leaked matches for %q: %+v", query, got)
		}
	}
	result := tool("kb_search", `{"kind":"projects","query":"Orchard","messages":false}`)
	assertPublic(result)
	if !strings.Contains(result, "Orchard log") || len(matches("Orchard")) != 2 {
		t.Fatalf("search lost visible metadata or log: %s", result)
	}
	result = tool("kb_get", `{"kind":"projects","id":"source","section":"log"}`)
	assertPublic(result)
	if !strings.Contains(result, "Orchard log") {
		t.Fatalf("log pagination lost visible evidence: %s", result)
	}
}

type projectSourceModel struct{}

func (projectSourceModel) JSONMax(_ context.Context, _, _ string, _ int, out any) error {
	return json.Unmarshal([]byte(`{"summary":"Original project summary","one_line":"Original one line"}`), out)
}

// kb_list and kb_get say a project needs review and why, and kb_update refuses a field it does not take and a write a
// reference-only project refuses. Over HTTP and RPC the freshness and the policy are the component's
// (TestKBProjectFreshnessHTTPAndRPC there).
func TestKBProjectFreshnessTools(t *testing.T) {
	ctx := context.Background()
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	e.Model, e.ModelFor = projectSourceModel{}, nil
	callTool := func(name, raw string) string {
		t.Helper()
		out, err := runTool(s, "example", name, json.RawMessage(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}
	callTool("kb_update", `{"kind":"projects","id":"garden","log":"Original evidence"}`)
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("refresh = %d", n)
	}
	callTool("kb_update", `{"kind":"projects","id":"garden","summary":"Owner summary","log":"Newer evidence"}`)
	for _, name := range []string{"kb_list", "kb_get"} {
		out := callTool(name, `{"kind":"projects","id":"garden"}`)
		for _, want := range []string{`"needs_review":true`, `"review_reason":"summary_edited"`, `"timeline_through":`, `"review_by":"persona"`, `"uncovered_evidence_count":1`} {
			if !strings.Contains(out, want) {
				t.Errorf("%s is missing %s: %s", name, want, out)
			}
		}
	}
	for _, a := range []string{`{"kind":"projects","id":"garden","one_line":"fake"}`, `{"kind":"projects","id":"garden","writer":"fake"}`} {
		if _, err := runTool(s, "example", "kb_update", json.RawMessage(a)); err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Fatalf("unsupported update field accepted: %s (%v)", a, err)
		}
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/v1/kb/projects/garden",
		strings.NewReader(`{"project_mode":"reference-only","source_urls":["https://example.org/garden"],"aliases":["Garden notes"]}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("could not set reference-only: %d %s", w.Code, w.Body)
	}
	if _, err := runTool(s, "example", "kb_update", json.RawMessage(`{"kind":"projects","id":"Garden notes","summary":"Forbidden summary"}`)); err == nil || !strings.Contains(err.Error(), "reference-only") {
		t.Fatalf("tool bypassed the boundary: %v", err)
	}
}

// The grants the root gives by an extension's trust (extensionGrantOf, the component's ExtensionGrant) decide which
// sensitive documents it reads: a granted category and no more, and nothing explicitly sensitive without a category
// (kbDocInfoUse, extension_trust.go). The assistant's kb tools gate them by the reader: the owner's own assistant
// finds and reads a sensitive document, an outward reader neither finds nor reads one. The writes and the gating over
// RPC and HTTP are the component's (TestKBPutDocRPCAndHTTPAndSensitivityGating there).
func TestKBSensitiveDocsThroughTheRoot(t *testing.T) {
	store := &trustMemStore{infoCategoryMemStore: &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}}}}
	s := kbServiceOn(t, newFakeHub(), store, t.TempDir(), nil)
	ctx := context.Background()
	setTestExtensionTrust(t, ctx, store, "enkeep-memory", assistantwire.ExtensionTrustOwner, nil)
	setTestExtensionTrust(t, ctx, store, "health-reader", assistantwire.ExtensionTrustThirdParty, []string{"health"})
	setTestExtensionTrust(t, ctx, store, "plain-reader", assistantwire.ExtensionTrustThirdParty, nil)
	e := kbEng(t, s)
	for _, d := range []kb.DocWrite{
		{ID: "whoop-weekly-2026-w48", Title: "WHOOP Weekly 2026-W48", Summary: "Recovery 81%", Body: "HealthTokenSecret HRV 72ms", Category: "health"},
		{ID: "finance-2026-11", Title: "Monthly Bills 2026-11", Body: "FinanceTokenSecret total 1200", Category: "finance"},
		{ID: "private-note", Title: "Private Reflection", Body: "PrivateTokenSecret personal reflection", Sensitive: true},
		{ID: "public-notes", Title: "Team Notes", Body: "PublicTokenOpen sprint retro", Category: "notes"},
	} {
		if _, err := e.PutUserDoc(d, time.Now()); err != nil {
			t.Fatalf("put %s: %v", d.ID, err)
		}
	}
	reads := func(ext, id string) bool {
		t.Helper()
		_, ok, err := s.knowledge.Request(assistantwire.WithEntriesReader(ctx, ext), assistantwire.MethodKBGet, json.RawMessage(`{"kind":"docs","id":"`+id+`"}`))
		if !ok {
			t.Fatal("kb.get not handled")
		}
		return err == nil
	}
	// private-note is sensitive with no category (kbDocInfoUse: the information is not known): only an owner-trusted
	// extension reads it, a granted third party no more than a plain one.
	for ext, want := range map[string]map[string]bool{
		"plain-reader":  {"whoop-weekly-2026-w48": false, "finance-2026-11": false, "private-note": false, "public-notes": true},
		"health-reader": {"whoop-weekly-2026-w48": true, "finance-2026-11": false, "private-note": false, "public-notes": true},
		"enkeep-memory": {"whoop-weekly-2026-w48": true, "finance-2026-11": true, "private-note": true, "public-notes": true},
	} {
		for id, read := range want {
			if got := reads(ext, id); got != read {
				t.Errorf("kb.get(%s, %s) read %v, want %v", ext, id, got, read)
			}
		}
	}

	if out, err := s.toolKB(ctx, "kb_search", json.RawMessage(`{"query":"HealthTokenSecret","kind":"docs","messages":false}`)); err != nil || !strings.Contains(out, "whoop-weekly-2026-w48") {
		t.Fatalf("user assistant kb_search health: %q %v", out, err)
	}
	if out, err := s.toolKB(ctx, "kb_get", json.RawMessage(`{"kind":"docs","id":"whoop-weekly-2026-w48"}`)); err != nil || !strings.Contains(out, "HealthTokenSecret") || !strings.Contains(out, "Recovery 81%") {
		t.Fatalf("user assistant kb_get health: %q %v", out, err)
	}
	outwardCtx := withOutwardReader(ctx)
	if out, err := s.toolKB(outwardCtx, "kb_search", json.RawMessage(`{"query":"HealthTokenSecret","messages":false}`)); err != nil || strings.Contains(out, "whoop-weekly-2026-w48") {
		t.Fatalf("outward kb_search leaked health doc: %q %v", out, err)
	}
	if out, err := s.toolKB(outwardCtx, "kb_list", json.RawMessage(`{"kind":"docs"}`)); err != nil || strings.Contains(out, "whoop-weekly-2026-w48") || !strings.Contains(out, "public-notes") {
		t.Fatalf("outward kb_list leaked sensitive doc: %q %v", out, err)
	}
	if _, err := s.toolKB(outwardCtx, "kb_get", json.RawMessage(`{"kind":"docs","id":"whoop-weekly-2026-w48"}`)); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("outward kb_get health doc = %v, want ErrNotFound", err)
	}
	if out, err := s.toolKB(outwardCtx, "kb_get", json.RawMessage(`{"kind":"docs","id":"public-notes"}`)); err != nil || !strings.Contains(out, "PublicTokenOpen") {
		t.Fatalf("outward kb_get public doc failed: %q %v", out, err)
	}
	for _, id := range []string{".public-notes", "../public-notes", "", ".."} {
		args, err := json.Marshal(map[string]string{"kind": "docs", "id": id})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.toolKB(outwardCtx, "kb_get", args); !errors.Is(err, kb.ErrNotFound) {
			t.Fatalf("outward kb_get accepted path %q: %v", id, err)
		}
	}
}

func TestKBUpdateEntityAndReplayMCPTool(t *testing.T) {
	hub := newFakeHub()
	hub.hello.KB = &KBSettings{}
	store := &memStore{}
	dir := t.TempDir()
	svc := withSettings(t, hub, New(Options{Hub: hub, Store: func() Store { return store }, Logf: testLogf(t),
		KB: &knowledge.Options{Dir: dir, KeyDir: t.TempDir()}}))
	t.Cleanup(svc.knowledge.End)
	project := map[string]any{"kind": "projects", "id": "sample-project", "op_id": "log-entry-1", "log": "First evidence"}
	for _, item := range []struct {
		args map[string]any
		want string
	}{
		{project, "Saved projects/sample-project."},
		{project, "Saved projects/sample-project."},
		{map[string]any{
			"kind": "topics", "id": "sample-topic", "create": true, "name": "Sample Topic", "op_id": "topic-1",
		}, "Saved topics/sample-topic."},
		{map[string]any{
			"kind": "people", "id": "sample-person", "create": true, "name": "Sample Person", "op_id": "person-1",
			"stable_identity": []kb.Handle{{Kind: kb.HandleEmail, Value: "sample@example.com"}},
		}, "Saved people/sample-person."},
	} {
		out, err := runTool(svc, "conv1", "kb_update", item.args)
		if err != nil || out != item.want {
			t.Fatalf("kb_update = %q, %v; want %q", out, err, item.want)
		}
	}
	project["log"] = "Changed evidence"
	if _, err := runTool(svc, "conv1", "kb_update", project); err == nil || !strings.Contains(err.Error(), "different payload") {
		t.Fatalf("same key with a changed log: %v", err)
	}
	state, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if entries := state.Log("sample-project", 10); len(entries) != 1 || !strings.Contains(entries[0], "First evidence") {
		t.Fatalf("project timeline: %q", entries)
	}
	if topic, ok := state.Topic("sample-topic"); !ok || topic.Name != "Sample Topic" {
		t.Fatalf("topic state: %+v", topic)
	}
	if person, ok := state.Person("sample-person"); !ok || person.Name != "Sample Person" || len(state.PersonHandles("sample-person")) != 1 {
		t.Fatalf("person state: %+v", person)
	}
}
