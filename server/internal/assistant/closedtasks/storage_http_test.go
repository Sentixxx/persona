package closedtasks

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestStorageReclaimRequiresExactPhysicalReceipt(t *testing.T) {
	component := New(workspaceTestHost{})
	now := time.Now()
	window := taskworkspace.ReclaimWindow{Setting: taskworkspace.RetentionSetting{Since: now}, Cutoff: now}
	record := taskworkspace.Record{WorkspaceID: "workspace", OperationID: "current", NodeOperationID: "current", State: "ready"}
	record.Plan.Source.Manager, record.Plan.Source.TodoID, record.Plan.Source.MachineID = "assistant", "task", "box"
	record.Plan.Digest = taskworkspace.Hash("test plan")
	record.InputDigest = taskworkspace.InputKey(record.Plan)
	check := func(machine string, closedAt time.Time, want string) {
		t.Helper()
		if reason := component.storageEligibility(&record, closedAt, machine, repositorywire.StorageManagedWorktree, window); reason != want {
			t.Fatalf("eligibility = %q, want %q", reason, want)
		}
	}
	check("box", now, "")
	check("box", now.Add(-time.Second), "retention_pending")
	check("other", now, "unknown_ownership")
	for _, alias := range []string{"", "previous"} {
		record.NodeOperationID = alias
		check("box", now, "unknown_ownership")
		if err := component.reclaimClosed(t.Context(), nil, taskworkspace.NewReclaimCandidate(record, now, 0), window, now); err != nil {
			t.Fatalf("a legacy record or alias initiated automatic cleanup: %v", err)
		}
	}
	record.NodeOperationID = record.OperationID
	record.Plan.Source.MachineID = "other"
	check("other", now, "unknown_ownership")
}

func TestStorageReclaimPreviewScope(t *testing.T) {
	var keys, restarted storagePreviewKeys
	now := time.Now()
	key, _ := keys.forMachine("box", repositorywire.RepoMirrorCacheDeleted)
	target := repositorywire.StorageTarget{
		ResourceID: repositorywire.StorageResourceID(taskworkspace.Hash("checkout")),
		Kind:       repositorywire.StorageManagedWorktree, PhysicalIdentity: "directory", ExpectedVersion: "v1",
	}
	preview := storagePreview{Target: target, Machine: "box", Expires: now.Add(10 * time.Minute), Revision: 3}
	selection := proto.StorageReclaimSelection{ResourceID: target.ResourceID, PreviewToken: key.sign(preview)}
	if decoded, ok := key.verify(selection, "box", now); !ok || decoded.Target != target || decoded.Revision != 3 {
		t.Fatal("valid confirmation did not retain its exact version")
	}
	reject := func(name string, current storagePreviewKey, choice proto.StorageReclaimSelection, machine string, when time.Time) {
		t.Helper()
		if _, ok := current.verify(choice, machine, when); ok {
			t.Fatalf("accepted %s", name)
		}
	}
	reject("another machine", key, selection, "other", now)
	reject("expired", key, selection, "box", preview.Expires)
	other := selection
	other.ResourceID = repositorywire.StorageResourceID(taskworkspace.Hash("other"))
	reject("another object", key, other, "box", now)
	other = selection
	other.PreviewToken = other.PreviewToken[:8] + "!" + other.PreviewToken[9:]
	reject("corrupt token", key, other, "box", now)
	preview.Target.ExpectedVersion = "v2"
	other.PreviewToken = key.sign(preview)
	other.PreviewToken = other.PreviewToken[:len(other.PreviewToken)-40] + selection.PreviewToken[len(selection.PreviewToken)-40:]
	reject("altered version", key, other, "box", now)
	afterRestart, _ := restarted.forMachine("box", repositorywire.RepoMirrorCacheDeleted)
	reject("restart", afterRestart, selection, "box", now)
	changed, _ := keys.forMachine("box", repositorywire.RepoMirrorDisabled)
	reject("mode switch", changed, selection, "box", now)
	back, _ := keys.forMachine("box", repositorywire.RepoMirrorCacheDeleted)
	reject("restored mode", back, selection, "box", now)
}

func TestStorageReclaimRouteRejectsInvalidConfirmation(t *testing.T) {
	mux := http.NewServeMux()
	Component{}.RegisterStorageRoutes(func(pattern string, handler http.HandlerFunc) { mux.Handle(pattern, handler) }, nil)
	selection := proto.StorageReclaimSelection{ResourceID: repositorywire.StorageResourceID(strings.Repeat("1", 64)), PreviewToken: "invalid"}
	body := proto.StorageReclaimRequest{Confirm: true, Selections: []proto.StorageReclaimSelection{selection}}
	check := func(role string, status int) {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/box/storage/reclaim", bytes.NewReader(data))
		req.Header.Set(assistantwire.RoleHeader, role)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("response %d, expected %d", response.Code, status)
		}
	}
	check("answer", http.StatusForbidden)
	check("full", http.StatusConflict)
	body.MirrorAction = repositorywire.RepoMirrorDisabled
	check("full", http.StatusBadRequest)
	body.MirrorAction = ""
	body.Selections = append(body.Selections, selection)
	check("full", http.StatusBadRequest)
	body.Selections = nil
	for index := range proto.StorageSelectionLimit + 1 {
		selection.ResourceID = repositorywire.StorageResourceID(taskworkspace.Hash(index))
		body.Selections = append(body.Selections, selection)
	}
	check("full", http.StatusBadRequest)
}

func TestStorageReclaimInventoryLimitAcrossKinds(t *testing.T) {
	report := proto.MachineGitStorageReport{
		ManagedWorktrees: make([]repositorywire.StorageResource, 40),
		ObjectStores:     make([]repositorywire.StorageResource, 50),
		RepoMirrors:      make([]repositorywire.StorageResource, 50),
	}
	for index := range report.RepoMirrors {
		report.RepoMirrors[index].EstimatedBytes = 10
	}
	report.LimitInventory()
	if !report.Partial || len(report.ManagedWorktrees)+len(report.ObjectStores)+len(report.RepoMirrors) != 96 || report.MirrorBytes != 60 {
		t.Fatalf("inventory exceeded the combined budget or counted hidden entries: %+v", report)
	}
}
