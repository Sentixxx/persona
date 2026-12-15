package visualevidence

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedirectAskUserNarrowCases(t *testing.T) {
	base := []any{"todo_1", "acceptance", "", "Is the task ready?", []byte(nil), false}
	if !redirectTest(base) {
		t.Fatal("explicit linked acceptance must redirect")
	}
	for _, mutate := range []func([]any){
		func(a []any) { a[0] = "" },
		func(a []any) { a[2] = "internal"; a[1] = "" },
		func(a []any) { a[1] = "priority"; a[3] = "Which database should we use?" },
		func(a []any) { a[1] = "irreversible"; a[3] = "Delete the production volume?" },
		func(a []any) { a[1] = ""; a[3] = "Log in on your phone" },
	} {
		a := append([]any(nil), base...)
		mutate(a)
		if redirectTest(a) {
			t.Errorf("must not redirect %+v", a)
		}
	}
	for _, text := range []string{"Please inspect the screenshot and confirm the UI.", "请查看截图并确认效果", "スクリーンショットを確認してください"} {
		a := []any{"todo_1", "priority", "", text, []byte(nil), false}
		if !redirectTest(a) {
			t.Errorf("output-inspection question %q must redirect", text)
		}
	}
	a := []any{"todo_1", "priority", "", "Ready to ship?", []byte(nil), true}
	if !redirectTest(a) {
		t.Error("ready decision with existing task evidence must redirect")
	}
}

func TestTaskReviewSkeletonIsValidJSONAndKeepsPlaceholders(t *testing.T) {
	raw := TaskReviewSkeleton("todo_1", "Approve the layout?", "Approve", []string{"Approve", "Hold"})
	start := strings.Index(raw, "{\n")
	if start < 0 {
		t.Fatalf("skeleton has no JSON: %s", raw)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw[start:]), &payload); err != nil {
		t.Fatalf("skeleton JSON invalid: %v\n%s", err, raw)
	}
	if payload["todo_id"] != "todo_1" || payload["verdict"] != "needs_user" || payload["why_owner"] != "acceptance" {
		t.Fatalf("payload = %#v", payload)
	}
	if !strings.Contains(raw, "visual_evidence") || !strings.Contains(raw, "nothing was persisted") {
		t.Fatalf("skeleton missing evidence guidance: %s", raw)
	}
}

func redirectTest(a []any) bool {
	return RedirectAskUser(a[0].(string), a[1].(string), a[2].(string), a[3].(string), a[4].([]byte), a[5].(bool))
}
