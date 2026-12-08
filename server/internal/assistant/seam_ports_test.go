package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
)

func TestNodeGraphIndexBackingResolvesWrappedStore(t *testing.T) {
	if got := nodeGraphIndexBacking(nil); got != nil {
		t.Fatalf("nodeGraphIndexBacking(nil) = %v, want nil", got)
	}
	if got := nodeGraphIndexBacking(&repositorystore.Store{}); got != nil {
		t.Fatalf("nodeGraphIndexBacking(&repositorystore.Store{}) = %v, want nil", got)
	}
	if got := nodeGraphIndexBacking(&db.DB{}); got == nil {
		t.Fatal("nodeGraphIndexBacking(&db.DB{}) = nil, want non-nil")
	}
	wrapped := repositorystore.New(&db.DB{})
	if got := nodeGraphIndexBacking(wrapped); got == nil {
		t.Fatal("nodeGraphIndexBacking(repositorystore.New(&db.DB{})) = nil, want non-nil")
	}
}
