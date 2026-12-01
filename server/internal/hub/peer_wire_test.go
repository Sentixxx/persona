package hub

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The peer-link calls keep the wire they had before they were typed (#18101).
func TestPeerHelloMethodKeepsLegacyWire(t *testing.T) {
	t.Run("with version", func(t *testing.T) {
		checkPeerWire(t, peerHelloMethod, "hello",
			peerHello{HubID: wireids.HubID("hub-test"), Name: "Test Hub", Version: "1.2.3", Epoch: 42},
			`{"hub_id":"hub-test","name":"Test Hub","version":"1.2.3","epoch":42}`)
	})
	t.Run("without version", func(t *testing.T) {
		checkPeerWire(t, peerHelloMethod, "hello",
			peerHello{HubID: wireids.HubID("hub-test"), Name: "Test Hub"},
			`{"hub_id":"hub-test","name":"Test Hub","epoch":0}`)
	})
}

func TestPeerUnpairMethodKeepsLegacyWire(t *testing.T) {
	checkPeerWire(t, peerUnpairMethod, "unpair", buswire.None{}, `{}`)
}

func TestPeerStreamOpenMethodKeepsLegacyWire(t *testing.T) {
	if peerStreamMethod.Name != "stream.open" {
		t.Fatalf("method = %q", peerStreamMethod.Name)
	}
	raw, err := json.Marshal(peerStreamOpen{ID: "d3_0a1b2c3d"})
	if err != nil || string(raw) != `{"id":"d3_0a1b2c3d"}` {
		t.Fatalf("wire value = %s, %v", raw, err)
	}
	var decoded peerStreamOpen
	if err := json.Unmarshal([]byte(`{"id":"a1_ffff","future":true}`), &decoded); err != nil || decoded.ID != "a1_ffff" {
		t.Fatalf("decoded = %#v, %v", decoded, err)
	}
}

func TestPeerRelayMethodKeepsLegacyWire(t *testing.T) {
	if peerRelayMethod.Name != "relay" {
		t.Fatalf("method = %q", peerRelayMethod.Name)
	}
	req := meshRelayReq{To: "hub-b", From: "hub-a", TTL: 8, Method: "creds.import", Params: json.RawMessage(`{"tokens":[]}`)}
	raw, err := json.Marshal(req)
	if want := `{"to":"hub-b","from":"hub-a","ttl":8,"method":"creds.import","params":{"tokens":[]}}`; err != nil || string(raw) != want {
		t.Fatalf("wire value = %s, %v, want %s", raw, err, want)
	}
	raw, _ = json.Marshal(meshRelayReq{To: "hub-b", From: "hub-a", TTL: 1, Method: "creds.revoked"})
	if want := `{"to":"hub-b","from":"hub-a","ttl":1,"method":"creds.revoked"}`; string(raw) != want {
		t.Fatalf("wire value without params = %s, want %s", raw, want)
	}
}

type peerCallerFunc func(context.Context, string, any, any) error

func (f peerCallerFunc) Call(ctx context.Context, method string, params, out any) error {
	return f(ctx, method, params, out)
}

// relayCall sends the relay request as before and decodes the relayed reply into the caller's destination; an empty
// reply leaves the destination as it was, as the untyped call did.
func TestRelayCallKeepsTheWireAndDecodesTheReply(t *testing.T) {
	for _, tc := range []struct{ reply, want string }{{`{"ok":true}`, `{"kept":1,"ok":true}`}, {``, `{"kept":1}`}} {
		c := peerCallerFunc(func(_ context.Context, method string, params, out any) error {
			raw, err := json.Marshal(params)
			if want := `{"to":"hub-b","from":"hub-a","ttl":8,"method":"creds.revoked","params":{"id":"x"}}`; method != "relay" || err != nil || string(raw) != want {
				t.Fatalf("call = %s %s (%v)", method, raw, err)
			}
			if tc.reply == "" { // the rpc peer decodes nothing for an empty result
				return nil
			}
			return json.Unmarshal([]byte(tc.reply), out)
		})
		out := map[string]any{"kept": 1}
		req := meshRelayReq{To: "hub-b", From: "hub-a", TTL: 8, Method: "creds.revoked", Params: json.RawMessage(`{"id":"x"}`)}
		if err := relayCall(t.Context(), c, req, &out); err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(out); string(got) != tc.want {
			t.Fatalf("reply %q decoded to %s, want %s", tc.reply, got, tc.want)
		}
		if err := relayCall(t.Context(), c, req, nil); err != nil {
			t.Fatalf("nil destination: %v", err)
		}
	}
}

// Both directions use the same wire type for each of these methods.
func checkPeerWire[T comparable](t *testing.T, method buswire.Method[T, T], wantName string, value T, wantJSON string) {
	t.Helper()
	if method.Name != wantName {
		t.Fatalf("method = %q, want %q", method.Name, wantName)
	}
	raw, err := json.Marshal(value)
	if err != nil || string(raw) != wantJSON {
		t.Fatalf("wire value = %s, %v, want %s", raw, err, wantJSON)
	}
	var decoded T
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded != value {
		t.Fatalf("decoded value = %#v, %v, want %#v", decoded, err, value)
	}
}
