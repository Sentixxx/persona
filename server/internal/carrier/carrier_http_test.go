package carrier

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestServeCarrierHTTPPropagatesAndReportsShareAuthorities(t *testing.T) {
	inShare := devicewire.ShareAuthority{Issuer: "hub-1", Machine: "desk", Generation: "gen-1"}
	raw, err := json.Marshal(assistantwire.HTTPRequest{
		Method:         http.MethodGet,
		Path:           "/api/v1/shares/test",
		ShareAuthority: &inShare,
	})
	if err != nil {
		t.Fatal(err)
	}

	var gotShare devicewire.ShareAuthority
	outShare := devicewire.ShareAuthority{Issuer: "hub-1", Machine: "desk", Generation: "gen-2"}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotShare = devicewire.ShareAuthorityOf(r.Context())
		if rep, ok := w.(devicewire.ShareAuthorityReporter); ok {
			rep.SetShareAuthority(outShare)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	resp, err := serveCarrierHTTP(context.Background(), handler, raw)
	if err != nil {
		t.Fatalf("serveCarrierHTTP: %v", err)
	}
	if gotShare != inShare {
		t.Fatalf("request ShareAuthority = %+v, want %+v", gotShare, inShare)
	}
	if resp.ShareAuthority == nil || *resp.ShareAuthority != outShare {
		t.Fatalf("response ShareAuthority = %+v, want %+v", resp.ShareAuthority, outShare)
	}
}
