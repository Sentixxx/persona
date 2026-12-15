package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestOptionalObjectAndSendMessageRejectMixedCaseAndUnicodeFoldKeys(t *testing.T) {
	// 1. optionalObject rejects duplicate identical keys, case-folded collisions, and non-ASCII Unicode-folding keys
	//    (such as long-s U+017F and Kelvin U+212A), while canonicalizing unique mixed-case ASCII keys to lowercase.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"identical duplicate key with null overwrite", `{"permission_mode":"bypassPermissions","permission_mode":null}`},
		{"mixed-case duplicate permission_mode", `{"permission_mode":"default","Permission_Mode":"bypassPermissions"}`},
		{"mixed-case duplicate skill_owner", `{"skill_owner":"","Skill_Owner":"spoof"}`},
		{"unicode long-s folding key", "{\"text\":\"hi\",\"permi\u017fsion_mode\":\"bypassPermissions\"}"},
		{"unicode Kelvin folding key", "{\"text\":\"hi\",\"\u212aeys\":[\"1\"]}"},
		{"json null body", `null`},
	} {
		t.Run("optionalObject/reject/"+tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			p, ok := optionalObject(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)), 4096)
			if ok || p != nil || w.Code != http.StatusBadRequest {
				t.Fatalf("optionalObject(%s): ok=%v code=%d p=%v, want 400 rejection", tc.name, ok, w.Code, p)
			}
		})
	}
	t.Run("optionalObject/canonicalize-mixed-case-ascii", func(t *testing.T) {
		body := `{"Text":"hi","Permission_Mode":"bypassPermissions","Skill_Owner":"spoof","Creation_ID":"spoof","Caller":{"kind":"device"},"Submission":{"id":"s1"},"Share_Authority":{"generation":1},"Client_Msg_ID":"first-msg:spoof","Todo_ID":"todo-1","Images":[{"data":"AA=="}],"Owner_Approval_Handled":"ix-1"}`
		w := httptest.NewRecorder()
		p, ok := optionalObject(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), 4096)
		if !ok || w.Code != http.StatusOK {
			t.Fatalf("optionalObject canonicalize: ok=%v code=%d", ok, w.Code)
		}
		for _, wantKey := range []string{"text", "permission_mode", "skill_owner", "creation_id", "caller", "submission", "share_authority", "client_msg_id", "todo_id", "images", "owner_approval_handled"} {
			if _, exists := p[wantKey]; !exists {
				t.Fatalf("optionalObject did not canonicalize %q: %v", wantKey, p)
			}
		}
	})

	h, m, _ := undeliveredHub(t, func(context.Context) error { return nil })
	wReserved := sendAs(h, m, `{"text":"hello","Client_Msg_ID":"`+assistantwire.FirstMessageIDPrefix+`spoof"}`)
	if wReserved.Code != http.StatusBadRequest || !strings.Contains(wReserved.Body.String(), `"client_msg_id_reserved"`) {
		t.Fatalf("mixed-case Client_Msg_ID reserved check: code=%d body=%s, want 400 client_msg_id_reserved", wReserved.Code, wReserved.Body.String())
	}

	w2 := sendAs(h, m, `{"text":"hello","owner_approval_handled":"fake-ix"}`)
	if strings.Contains(w2.Body.String(), `"approval_reply":true`) {
		t.Fatalf("caller-supplied owner_approval_handled triggered approval_reply short-circuit: %s", w2.Body.String())
	}
}
