package extmgr

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

type stubCoreMobile struct {
	places []UIPlace
}

func (s stubCoreMobile) Places(_ context.Context, _ i18n.Lang, _, _ string) []UIPlace {
	return s.places
}

func (s stubCoreMobile) UI(_ context.Context, _ i18n.Lang, _ string, _ wire.UIRequest) (extension.ActionResult, error) {
	return extension.ActionResult{View: &wire.View{Title: "ok", Sections: []wire.Section{}}}, nil
}

func TestCoreMobilePlacesPlatformFilter(t *testing.T) {
	m := &Manager{
		opts: Options{
			CoreMobile: stubCoreMobile{
				places: []UIPlace{{Extension: CoreMobileExtension, ID: "session-tree", Title: "Session Tree", Placement: "nav_page"}},
			},
		},
	}

	makeReq := func(platform string, role string) *httptest.ResponseRecorder {
		return httptest.NewRecorder()
	}
	_ = makeReq

	reqFor := func(platform, role string) []UIPlace {
		r := httptest.NewRequest("GET", "/api/v1/extensions/-/ui?platform="+platform, nil)
		r = r.WithContext(withPrincipal(r.Context(), principal{ID: "dev-1", Role: role}))
		return m.coreMobilePlaces(r, "")
	}

	if got := reqFor(wire.PlatformIos, roleFull); len(got) != 1 {
		t.Fatalf("expected ios full device to see core-mobile places, got %d", len(got))
	}
	if got := reqFor(wire.PlatformAndroid, roleFull); len(got) != 1 {
		t.Fatalf("expected android full device to see core-mobile places, got %d", len(got))
	}
	if got := reqFor(wire.PlatformWeb, roleFull); len(got) != 0 {
		t.Fatalf("expected web client to hide core-mobile places, got %d", len(got))
	}
	if got := reqFor(wire.PlatformIos, roleAnswer); len(got) != 0 {
		t.Fatalf("expected answer-only device to hide core-mobile places, got %d", len(got))
	}
}
