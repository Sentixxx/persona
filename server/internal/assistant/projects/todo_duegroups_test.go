package projects_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
)

func TestTodoDueGroupsReadContract(t *testing.T) {
	s := assistant.New(assistant.Options{Hub: projectHub{}})
	plain := createProjectTodo(t, s, `{"title":"No date"}`)
	past := createProjectTodo(t, s, fmt.Sprintf(`{"title":"Expired","due_at":%q}`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)))
	var reply struct {
		Todos []struct {
			ID    string `json:"id"`
			Group string `json:"due_group"`
		}
		Next *time.Time `json:"next_boundary"`
	}
	read := func(query string) {
		t.Helper()
		if err := json.Unmarshal(todoRequest(t, s, "GET", "/api/v1/todos"+query, ""), &reply); err != nil {
			t.Fatal(err)
		}
	}
	read("")
	groups := map[string]string{}
	for _, row := range reply.Todos {
		groups[row.ID] = row.Group
	}
	if groups[plain.ID] != "none" || groups[past.ID] != "overdue" || reply.Next != nil {
		t.Fatalf("base groups=%v, boundary=%v", groups, reply.Next)
	}
	future := createProjectTodo(t, s, `{"title":"Future","due_date":"2099-01-02"}`)
	for _, query := range []string{"", "?limit=1", "?closed_limit=1"} {
		read(query)
		if reply.Next == nil || !reply.Next.After(time.Now()) {
			t.Fatalf("%s boundary=%v", query, reply.Next)
		}
		found := false
		for _, row := range reply.Todos {
			if row.ID == future.ID {
				found = true
				if row.Group != "later" {
					t.Fatalf("%s future group=%s", query, row.Group)
				}
			}
		}
		if !found {
			t.Fatalf("%s missing future row", query)
		}
	}
}
