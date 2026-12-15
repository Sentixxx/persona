package assistant

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ledgertest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

type decisionImageStore struct {
	*parkOwnerStore
	todoStore
	pending db.DecisionImage
}

var _ supervisionStore = (*decisionImageStore)(nil)

func (store *decisionImageStore) LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error {
	panic("unexpected reviewer change")
}

func (store *decisionImageStore) ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error) {
	panic("unexpected task closure")
}

func (store *decisionImageStore) PutPendingDecisionImage(ctx context.Context, image db.DecisionImage) error {
	store.pending = image
	return nil
}

func (store *decisionImageStore) PendingDecisionImageContent(ctx context.Context, task, id string) (db.DecisionImage, error) {
	if store.pending.TodoID != task || store.pending.EvidenceID != id {
		return db.DecisionImage{}, db.ErrTodoImageNotFound
	}
	return store.pending, nil
}

func (store *decisionImageStore) DecisionImageContent(ctx context.Context, task, key string, position int) (db.DecisionImage, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	row := store.rows[task]
	for _, image := range row.DecisionImages {
		if row.DecisionAskKey == key && image.Position == position {
			return db.DecisionImage{TodoID: task, AskKey: key, Position: position, Mime: image.Mime, Data: image.Data}, nil
		}
	}
	return db.DecisionImage{}, db.ErrTodoImageNotFound
}

func TestDecisionEvidenceAuthorizationAndPersistence(t *testing.T) {
	ctx := t.Context()
	ledger := newParkOwnerStore()
	store := &decisionImageStore{parkOwnerStore: ledger, todoStore: &ruleTodos{}}
	root := t.TempDir()
	hub := newFakeHub().withMachine()
	hub.sessions["server"] = []proto.Session{{SessionID: "conv1", Assistant: true}, {SessionID: "side", Assistant: true}}
	service := New(Options{Hub: hub, Store: func() Store { return store }, DecisionScratchRoot: root, Logf: t.Logf})
	setSettings(t, service, func(settings *Settings) { settings.Main, settings.MachineID = "conv1", "server" })
	now := time.Now().UTC()
	todo := Todo{ID: "todo_images", Title: "Inspect images", Origin: "conv1", CreatedAt: now, UpdatedAt: now,
		Agents:      []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/code/app", LinkedAt: now}},
		Supervision: &Supervision{Supervisor: "conv1", State: reviewPending, UpdatedAt: now}}
	service.todos.mu.Lock()
	service.todos.loaded, service.todos.todos = true, map[string]*Todo{todo.ID: &todo}
	service.todos.mu.Unlock()
	path, bad, outside, escape, data := ledgertest.DecisionImageFiles(t, root, pngData(t, 2, 3))
	t.Run("review access cannot import shared scratch across conversations", func(t *testing.T) {
		other := todo
		other.ID, other.Origin = "other_task", "side"
		service.todos.mu.Lock()
		service.todos.todos[other.ID] = &other
		service.todos.mu.Unlock()
		if _, ok := (taskMedia{service, other.ID}).reviewable(ctx, "conv1"); !ok || service.askPolicyBlocked(ctx, other, nil) {
			t.Fatal("fixture must allow ordinary task review")
		}
		raw, _ := json.Marshal(map[string]string{"todo_id": other.ID, "path": path})
		if _, err := toolTodoEvidenceAdd(ctx, service, "conv1", raw); err == nil || store.pending.EvidenceID != "" {
			t.Fatal("imported another conversation's screenshot")
		}
	})
	args, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "path": path})
	if _, err := toolTodoEvidenceAdd(ctx, service, "other", args); err == nil || store.pending.EvidenceID != "" {
		t.Fatal("unauthorized evidence import")
	}
	result, err := toolTodoEvidenceAdd(ctx, service, "conv1", args)
	if err != nil || store.pending.EvidenceID == "" || strings.Contains(result, root) {
		t.Fatalf("evidence import %q, %v", result, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	review := rolloutDecision()
	review["visual_evidence"] = map[string]any{"screenshots": []map[string]string{{"evidence_id": store.pending.EvidenceID}}}
	review["todo_id"] = todo.ID
	unauthorized, _ := json.Marshal(review)
	if _, err := service.runTool(ctx, "server", "other", "task_review", unauthorized); err == nil || len(store.rows) != 0 {
		t.Fatal("unauthorized review created a decision")
	}
	if _, err := reviewErr(service, todo.ID, review); err != nil {
		t.Fatal(err)
	}
	ask := service.todoAsks(ctx)[todo.ID]
	if ask.VisualEvidence == nil || len(ask.VisualEvidence.Screenshots) != 1 {
		t.Fatalf("missing decision evidence %+v", ask)
	}
	store.pending = db.DecisionImage{}
	url := ask.VisualEvidence.Screenshots[0].ImageURL
	get := func(role, url string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, url, nil)
		request.Header.Set(RoleHeader, role)
		response := httptest.NewRecorder()
		service.ServeHTTP(response, request)
		return response
	}
	if url == "" || strings.Contains(url, root) {
		t.Fatalf("unsafe image URL %q", url)
	}
	if response := get("full", url); response.Code != 200 || !bytes.Equal(response.Body.Bytes(), data) {
		t.Fatalf("missing committed screenshot %d", response.Code)
	}
	if response := get("read", url); response.Code == 200 {
		t.Fatal("unexpected read-only media access")
	}
	if response := get("answer", strings.Replace(url, todo.ID, "other", 1)); response.Code != 404 {
		t.Fatalf("cross-task link returned %d", response.Code)
	}
	before := parkOwnerLedger(t, service, ledger, todo.ID)
	for _, shot := range []map[string]string{
		{"path": path}, {"path": bad, "img_key": "img_v3_0001_valid"}, {"path": escape, "preview_url": "https://example.com/a"},
		{"path": outside}, {"evidence_id": "ev_other"},
	} {
		review["visual_evidence"] = map[string]any{"screenshots": []map[string]string{shot}}
		if _, err := reviewErr(service, todo.ID, review); err == nil || strings.Contains(err.Error(), root) {
			t.Fatalf("unsafe rejection %v", err)
		}
		if parkOwnerLedger(t, service, ledger, todo.ID) != before || get("full", url).Code != 200 {
			t.Fatal("invalid image replaced the pending decision")
		}
	}
	service.todos.mu.Lock()
	service.todos.todos[todo.ID].Agents[0].SessionID = "another"
	service.todos.mu.Unlock()
	if response := get("full", url); response.Code != 404 || strings.Contains(response.Body.String(), root) {
		t.Fatalf("stale link returned %d", response.Code)
	}
}

// A to-do's pictures (#11084) use the existing image input ({id,mime,data}) and private media-read contract. The
// response carries metadata and a manager-relative URL, never the bytes or a machine-local path in every list row.
type todoImageView struct {
	ID     string `json:"id"`
	Mime   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	URL    string `json:"url"`
	Data   string `json:"data"`
	Path   string `json:"path"`
}

type todoWithImages struct {
	ID     string          `json:"id"`
	Title  string          `json:"title"`
	Notes  string          `json:"notes"`
	Images []todoImageView `json:"images"`
}

func todoImageInput(id, mime, data string) map[string]any {
	return map[string]any{"id": id, "mime": mime, "data": data}
}

func postTodoImages(t *testing.T, e *todoEnv, role, op string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/todos", bytes.NewReader(raw))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	if op != "" {
		r.Header.Set("X-Persona-Op-Id", op)
	}
	w := httptest.NewRecorder()
	e.s.ServeHTTP(w, r)
	return w
}

func decodeTodoWithImages(t *testing.T, raw []byte) todoWithImages {
	t.Helper()
	var out struct{ Todo todoWithImages }
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode to-do: %v: %s", err, raw)
	}
	return out.Todo
}

func getTodoWithImages(t *testing.T, e *todoEnv, id string) todoWithImages {
	t.Helper()
	return decodeTodoWithImages(t, e.must(http.MethodGet, "/api/v1/todos/"+id, "").Body.Bytes())
}

func checkTodoImageViews(t *testing.T, got []todoImageView, want []map[string]any, width, height int) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("images = %+v, want %d", got, len(want))
	}
	for i, img := range got {
		if img.ID != want[i]["id"] || img.Mime != want[i]["mime"] || img.Width != width || img.Height != height {
			t.Errorf("image %d = %+v", i, img)
		}
		if img.URL == "" || !strings.HasPrefix(img.URL, "/api/v1/todos/") || strings.HasPrefix(img.URL, "//") {
			t.Errorf("image %d URL %q is not a manager-relative to-do media URL", i, img.URL)
		}
		if img.Data != "" || img.Path != "" {
			t.Errorf("image %d list metadata leaks bytes or a local path: %+v", i, img)
		}
	}
}

func TestTodoImagesCreateReadAndReload(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		images := []map[string]any{
			todoImageInput("d0000000-0000-4000-8000-000000000001", "image/png", pngData(t, 2, 3)),
			todoImageInput("d0000000-0000-4000-8000-000000000002", "image/jpeg", jpegData(t, 2, 3)),
		}
		w := postTodoImages(t, e, "", "d0000000-0000-4000-8000-000000000010", map[string]any{
			"title": "Fix the clipped screen", "notes": "The screenshots show the two broken states.", "images": images,
		})
		if w.Code != http.StatusOK {
			t.Fatalf("create with images: %d %s", w.Code, w.Body)
		}
		created := decodeTodoWithImages(t, w.Body.Bytes())
		if created.ID == "" || created.Title != "Fix the clipped screen" || created.Notes != "The screenshots show the two broken states." {
			t.Fatalf("created = %+v", created)
		}
		checkTodoImageViews(t, created.Images, images, 2, 3)

		// Creating, including uploading the pictures, is not an implicit Agent handoff or external message.
		e.f.mu.Lock()
		starts, agentSends := len(e.f.starts), len(e.f.agentSent)
		e.f.mu.Unlock()
		if starts != 0 || agentSends != 0 {
			t.Fatalf("create started/sent to an Agent: starts=%d sends=%d", starts, agentSends)
		}

		read := func() todoWithImages { return getTodoWithImages(t, e, created.ID) }
		fresh := read()
		checkTodoImageViews(t, fresh.Images, images, 2, 3)
		if !reflect.DeepEqual(fresh.Images, created.Images) {
			t.Fatalf("fresh GET changed the image association:\ncreate %+v\nGET    %+v", created.Images, fresh.Images)
		}
		for i, img := range fresh.Images {
			want, err := base64.StdEncoding.DecodeString(images[i]["data"].(string))
			if err != nil {
				t.Fatal(err)
			}
			for _, role := range []string{"", "answer"} { // the same caller/manager read path as the to-do
				got := e.doAs(role, http.MethodGet, img.URL, "")
				if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want) {
					t.Fatalf("GET %s as %q: %d, %d bytes", img.URL, role, got.Code, got.Body.Len())
				}
				if got.Header().Get("Content-Type") != images[i]["mime"] || got.Header().Get("X-Content-Type-Options") != "nosniff" ||
					got.Header().Get("Cache-Control") != "private, no-store" {
					t.Errorf("GET %s headers = %v", img.URL, got.Header())
				}
			}
		}

		if database != nil {
			reloadTodos(t, e.s) // a manager restart, not merely a second read of its cache
			again := read()
			checkTodoImageViews(t, again.Images, images, 2, 3)
			if !reflect.DeepEqual(again.Images, created.Images) {
				t.Fatalf("reload lost the persisted image association: %+v", again.Images)
			}
		}

		// An old/no-image client keeps the old request and response shape; additive metadata is not required of it.
		plain := postTodoImages(t, e, "", "", map[string]any{"title": "Plain to-do", "notes": "unchanged"})
		if plain.Code != http.StatusOK {
			t.Fatalf("plain create: %d %s", plain.Code, plain.Body)
		}
		var raw struct{ Todo map[string]json.RawMessage }
		if err := json.Unmarshal(plain.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if images, present := raw.Todo["images"]; present && string(images) != "[]" && string(images) != "null" {
			t.Fatalf("no-image create changed the response with %s", images)
		}
	})
}

// A task_plan start on the to-do uses the same stored material as the app's manual new/existing-Agent handoffs.
func TestTodoTaskPlanCarriesImages(t *testing.T) {
	e := newTodoEnv(t, nil)
	data := pngData(t, 2, 3)
	created := decodeTodoWithImages(t, postTodoImages(t, e, "", "", map[string]any{
		"title": "Inspect the screenshot", "images": []map[string]any{todoImageInput("d0000000-0000-4000-8000-000000000001", "image/png", data)},
	}).Body.Bytes())
	if _, _, err := e.s.startTaskAgent(t.Context(), &PlanTask{TodoID: created.ID, Prompt: "Read the attached picture", Machine: "server", Cwd: "/code", Readonly: true}, false); err != nil {
		t.Fatal(err)
	}
	e.f.mu.Lock()
	starts := append([]map[string]any(nil), e.f.starts...)
	e.f.mu.Unlock()
	if len(starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(starts))
	}
	raw, err := json.Marshal(starts[0]["images"])
	if err != nil {
		t.Fatal(err)
	}
	var images []proto.Image
	if err := json.Unmarshal(raw, &images); err != nil {
		t.Fatal(err)
	}
	if len(images) != 1 || images[0].Mime != "image/png" || images[0].Data != data {
		t.Fatalf("task_plan images = %#v, want the stored PNG", starts[0]["images"])
	}
}

func TestTodoImageValidationCreatesNothing(t *testing.T) {
	png := pngData(t, 1, 1)
	tooMany := make([]map[string]any, kb.MaxPhotos+1)
	for i := range tooMany {
		tooMany[i] = todoImageInput(fmt.Sprintf("d0000000-0000-4000-8000-%012d", i+1), "image/png", png)
	}
	for _, tc := range []struct {
		name   string
		images any
		want   int
	}{
		{"not an image", []map[string]any{todoImageInput("d0000000-0000-4000-8000-000000000001", "image/png", base64.StdEncoding.EncodeToString([]byte("not a PNG")))}, http.StatusBadRequest},
		{"unsupported MIME", []map[string]any{todoImageInput("d0000000-0000-4000-8000-000000000001", "image/gif", png)}, http.StatusBadRequest},
		{"false MIME label", []map[string]any{todoImageInput("d0000000-0000-4000-8000-000000000001", "image/jpeg", png)}, http.StatusBadRequest},
		{"invalid base64", []map[string]any{todoImageInput("d0000000-0000-4000-8000-000000000001", "image/png", "not base64!")}, http.StatusBadRequest},
		{"empty image", []map[string]any{todoImageInput("d0000000-0000-4000-8000-000000000001", "image/png", "")}, http.StatusBadRequest},
		{"oversize image", []map[string]any{todoImageInput("d0000000-0000-4000-8000-000000000001", "image/png", base64.StdEncoding.EncodeToString(make([]byte, maxPhotoBytes+1)))}, http.StatusRequestEntityTooLarge},
		{"too many images", tooMany, http.StatusRequestEntityTooLarge},
		{"malformed image entry", []any{map[string]any{"id": "d0000000-0000-4000-8000-000000000001", "mime": "image/png", "data": 42}}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTodoEnv(t, nil)
			w := postTodoImages(t, e, "", "", map[string]any{"title": "Must not be created", "notes": "retain this only in the dialog", "images": tc.images})
			if w.Code != tc.want {
				t.Errorf("create = %d %s, want %d", w.Code, w.Body, tc.want)
			}
			if got := e.list(); len(got) != 0 {
				t.Fatalf("rejected images left a partial to-do: %+v", got)
			}
			e.f.mu.Lock()
			starts, sends := len(e.f.starts), len(e.f.agentSent)
			e.f.mu.Unlock()
			if starts != 0 || sends != 0 {
				t.Fatalf("rejected create reached an Agent: starts=%d sends=%d", starts, sends)
			}
		})
	}
}

func TestTodoImageCreateReadOnlyCreatesNothing(t *testing.T) {
	e := newTodoEnv(t, nil)
	w := postTodoImages(t, e, "answer", "", map[string]any{
		"title": "Watch must not write", "images": []map[string]any{todoImageInput("d0000000-0000-4000-8000-000000000001", "image/png", pngData(t, 1, 1))},
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("read-only create = %d %s", w.Code, w.Body)
	}
	if got := e.list(); len(got) != 0 {
		t.Fatalf("read-only create left a to-do: %+v", got)
	}
}

// Repository-enabled creation uses the same image contract and the same atomic write as ordinary creation. A bad
// association cannot leave a to-do whose pictures need later reconciliation; a good one survives a manager restart.
func TestTodoRepositoryImagesCreateAtomically(t *testing.T) {
	database, err := db.Open(t.Context(), newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	s, _ := repositoryService(t, database)
	w := placeDo(s, "", http.MethodPost, repoBase, `{"url":"https://github.com/example/web"}`)
	var saved struct{ Repository RepositoryBinding }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &saved) != nil {
		t.Fatalf("save repository: %d %s", w.Code, w.Body)
	}
	image := todoImageInput("d0000000-0000-4000-8000-000000000001", "image/png", pngData(t, 2, 3))
	create := func(repoID string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{
			"title": "Linked screenshot work", "notes": "keep the image and association together", "images": []map[string]any{image},
			"repository_bindings": map[string]any{"catalog_revision": 1, "repositories": []map[string]any{{"repo_id": repoID, "links": []map[string]any{{"kind": "issue", "number": "7"}}}}},
		})
		return placeDo(s, "", http.MethodPost, "/api/v1/todos", string(raw))
	}
	if w := create("foreign_repo"); w.Code != http.StatusNotFound {
		t.Fatalf("bad repository with an image = %d %s", w.Code, w.Body)
	}
	if rows, err := database.ListTodos(t.Context()); err != nil || len(rows) != 0 {
		t.Fatalf("bad repository left a partial to-do/image association: %+v, %v", rows, err)
	}
	w = create(saved.Repository.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("repository create with image: %d %s", w.Code, w.Body)
	}
	created := decodeTodoWithImages(t, w.Body.Bytes())
	checkTodoImageViews(t, created.Images, []map[string]any{image}, 2, 3)
	restarted, _ := repositoryService(t, database)
	e := &todoEnv{t: t, s: restarted}
	fresh := getTodoWithImages(t, e, created.ID)
	checkTodoImageViews(t, fresh.Images, []map[string]any{image}, 2, 3)
	if rows, err := database.ListTodos(t.Context()); err != nil || len(rows) != 1 {
		t.Fatalf("stored to-dos = %+v, %v", rows, err)
	}
}
