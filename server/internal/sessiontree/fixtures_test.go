package sessiontree_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func TestSessionTreeSharedFixtures(t *testing.T) {
	path := filepath.Join("..", "..", "..", "spec", "fixtures", "session-tree", "cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read shared fixtures %s: %v", path, err)
	}
	var doc struct {
		Version int `json:"version"`
		Cases   []struct {
			Name  string `json:"name"`
			Input struct {
				Persisted []proto.SessionTreeNode `json:"persisted"`
				Sessions  []proto.Session         `json:"sessions"`
				Query     proto.SessionTreeQuery  `json:"query"`
			} `json:"input"`
			Expected json.RawMessage `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal shared fixtures: %v", err)
	}
	if doc.Version != 1 || len(doc.Cases) == 0 {
		t.Fatalf("unexpected fixture version=%d cases=%d", doc.Version, len(doc.Cases))
	}

	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := sessiontree.ProjectForest(tc.Input.Persisted, tc.Input.Sessions, tc.Input.Query)
			gotBytes, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("marshal projection: %v", err)
			}
			var gotObj, wantObj any
			if err := json.Unmarshal(gotBytes, &gotObj); err != nil {
				t.Fatalf("unmarshal got: %v", err)
			}
			if err := json.Unmarshal(tc.Expected, &wantObj); err != nil {
				t.Fatalf("unmarshal expected: %v", err)
			}
			if !reflect.DeepEqual(gotObj, wantObj) {
				gotPretty, _ := json.MarshalIndent(gotObj, "", "  ")
				wantPretty, _ := json.MarshalIndent(wantObj, "", "  ")
				t.Fatalf("fixture %s mismatch\n--- got ---\n%s\n--- want ---\n%s", tc.Name, gotPretty, wantPretty)
			}
		})
	}
}
