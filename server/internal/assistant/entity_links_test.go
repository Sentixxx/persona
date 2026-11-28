package assistant

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPeerEntityResourcesAndArbitraryLinks(t *testing.T) {
	s := newTestService(t, newFakeHub())

	// 1. Create peer ResourceEntity nodes (PR, Doc, Issue)
	for id, body := range map[string]string{
		"pr-17648":    `{"kind":"pr","uri":"https://github.com/nwverse/persona/pull/17648","title":"Execution Pools","status":"open"}`,
		"rfc-pools":   `{"kind":"doc","uri":"https://github.com/nwverse/persona/blob/main/docs/assistant/execution-pools.md","title":"Pools Design"}`,
		"issue-17648": `{"kind":"issue","uri":"https://github.com/nwverse/persona/issues/17648","title":"Execution Pools Tracking","status":"open"}`,
	} {
		w := request(s, http.MethodPut, "/api/v1/entities/resources/"+id, body)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT resource %s: %d %s", id, w.Code, w.Body.String())
		}
	}

	// 2. Link arbitrary peers:
	//   - Session -> Session (parent across machines!)
	//   - Session -> Resource (produced PR)
	//   - Resource -> Resource (PR fixes Issue, PR references RFC Doc)
	//   - Extension node -> Session (relates)
	for id, body := range map[string]string{
		"lnk-sess-parent": `{"from":"session:devbox/s1","to":"session:mac/s2","relation":"parent"}`,
		"lnk-sess-pr":     `{"from":"session:devbox/s1","to":"resource:pr-17648","relation":"produced"}`,
		"lnk-pr-issue":    `{"from":"resource:pr-17648","to":"resource:issue-17648","relation":"fixes"}`,
		"lnk-pr-rfc":      `{"from":"resource:pr-17648","to":"resource:rfc-pools","relation":"references"}`,
		"lnk-ext-sess":    `{"from":"ext:workboard/card-1","to":"session:devbox/s1","relation":"relates"}`,
	} {
		w := request(s, http.MethodPut, "/api/v1/entities/links/"+id, body)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT link %s: %d %s", id, w.Code, w.Body.String())
		}
	}

	// 3. Cycle prevention on parent relation: mac/s2 -> devbox/s1 must return 409 Conflict
	w := request(s, http.MethodPut, "/api/v1/entities/links/lnk-cycle", `{"from":"session:mac/s2","to":"session:devbox/s1","relation":"parent"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 on parent cycle, got %d %s", w.Code, w.Body.String())
	}

	// 4. Query 1-hop links by node=resource:pr-17648 returns all 3 connected edges + inline resources
	w = request(s, http.MethodGet, "/api/v1/entities/links?node=resource:pr-17648", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET links: %d %s", w.Code, w.Body.String())
	}
	var view proto.EntityLinksView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Links) != 3 {
		t.Fatalf("expected 3 links touching pr-17648, got %d: %+v", len(view.Links), view.Links)
	}
	if len(view.Resources) != 3 {
		t.Fatalf("expected 3 inline referenced resources, got %d: %+v", len(view.Resources), view.Resources)
	}

	// 5. attachSessionStartLinks attaches initial links when starting a session (both directions)
	created, err := s.attachSessionStartLinks(t.Context(), proto.SessionEntityRef("mac", "s3"), []proto.EntityLinkInput{
		{Peer: proto.SessionEntityRef("devbox", "s1"), Direction: "from", Relation: proto.EntityLinkParent},
		{Peer: proto.ResourceEntityRef("rfc-pools"), Direction: "to", Relation: proto.EntityLinkReferences},
	})
	if err != nil {
		t.Fatalf("attachSessionStartLinks: %v", err)
	}
	if len(created) != 2 {
		t.Fatalf("expected 2 created links, got %d", len(created))
	}
	if created[0].From != "session:devbox/s1" || created[0].To != "session:mac/s3" || created[0].Relation != proto.EntityLinkParent {
		t.Fatalf("unexpected parent link: %+v", created[0])
	}
	if created[1].From != "session:mac/s3" || created[1].To != "resource:rfc-pools" {
		t.Fatalf("unexpected ref link: %+v", created[1])
	}

	// 6. Deleting a resource cleans up its dangling links while preserving unrelated links
	w = request(s, http.MethodDelete, "/api/v1/entities/resources/pr-17648", "")
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE resource: %d %s", w.Code, w.Body.String())
	}
	w = request(s, http.MethodGet, "/api/v1/entities/links?node=resource:pr-17648", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"links":[]`) {
		t.Fatalf("expected dangling links cleaned up, got %d %s", w.Code, w.Body.String())
	}
}
