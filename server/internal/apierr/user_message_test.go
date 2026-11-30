package apierr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type machineNotingWriter struct {
	http.ResponseWriter
	notedStatus int
	notedBody   map[string]any
}

func (n *machineNotingWriter) NoteError(status int, body map[string]any) {
	n.notedStatus = status
	n.notedBody = body
}

func (n *machineNotingWriter) Unwrap() http.ResponseWriter { return n.ResponseWriter }

func TestCallUserMessageCovers5xxAndModeRefusals(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		namedKey   string
		hereKey    string
	}{
		{"offline", ErrOffline, http.StatusServiceUnavailable, "apierr-apierr.computer_offline", "apierr-apierr.computer_offline_here"},
		{"unreachable", fmt.Errorf("rpc: %w", rpc.ErrClosed), http.StatusBadGateway, "apierr-apierr.computer_unreachable", "apierr-apierr.computer_unreachable_here"},
		{"timeout", fmt.Errorf("rpc: %w", context.DeadlineExceeded), http.StatusBadGateway, "apierr-apierr.computer_timeout", "apierr-apierr.computer_timeout_here"},
		{"internal", errors.New("unexpected crash"), http.StatusBadGateway, "apierr-apierr.computer_failed", "apierr-apierr.computer_failed_here"},
		{"delivery_unknown", &rpc.Error{Code: "delivery_unknown", Message: "uncertain", Data: json.RawMessage(`{"delivered":"unknown"}`)}, http.StatusBadGateway, "apierr-apierr.computer_delivery_unknown", "apierr-apierr.computer_delivery_unknown_here"},
		{"terminal_not_ready", &rpc.Error{Code: proto.CodeTerminalNotReady, Message: "not ready", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}, http.StatusServiceUnavailable, "apierr-apierr.computer_terminal_not_ready", "apierr-apierr.computer_terminal_not_ready_here"},
	}

	for _, tc := range cases {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			t.Run(tc.name+"/"+string(lang)+"/named", func(t *testing.T) {
				rec := httptest.NewRecorder()
				w := WithMachine(langWriter{rec, lang}, "Studio")
				body := call(t, w, rec, tc.err)
				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
				}
				want := i18n.T(lang, tc.namedKey, i18n.Args{"machine": "Studio"})
				if body["user_message"] != want {
					t.Fatalf("user_message = %q, want %q", body["user_message"], want)
				}
				if body["machine_name"] != "Studio" {
					t.Fatalf("machine_name = %v, want Studio", body["machine_name"])
				}
				if !strings.Contains(want, "Studio") {
					t.Fatalf("user_message %q should name Studio", want)
				}
			})

			t.Run(tc.name+"/"+string(lang)+"/here", func(t *testing.T) {
				rec := httptest.NewRecorder()
				body := call(t, langWriter{rec, lang}, rec, tc.err)
				want := i18n.T(lang, tc.hereKey)
				if body["user_message"] != want {
					t.Fatalf("user_message = %q, want %q", body["user_message"], want)
				}
				if body["machine_name"] != nil {
					t.Fatalf("machine_name = %v, want nil", body["machine_name"])
				}
			})
		}
	}

	// Computer-named mode refusals (409) carry machine_name and user_message while preserving error for older clients.
	for code, namedKey := range modesMachineUserKeys {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			t.Run(code+"/"+string(lang), func(t *testing.T) {
				rec := httptest.NewRecorder()
				w := WithMachine(langWriter{rec, lang}, "Linux Box")
				body := call(t, w, rec, &rpc.Error{Code: code, Message: "node message", Data: json.RawMessage(`{"delivered":"none"}`)})
				if rec.Code != http.StatusConflict {
					t.Fatalf("status = %d, want 409", rec.Code)
				}
				wantErr := i18n.T(lang, rpcFailureKeys[code])
				if body["error"] != wantErr {
					t.Fatalf("error = %q, want %q", body["error"], wantErr)
				}
				wantUM := i18n.T(lang, namedKey, i18n.Args{"machine": "Linux Box"})
				if body["user_message"] != wantUM || body["machine_name"] != "Linux Box" {
					t.Fatalf("body = %v, want user_message=%q machine_name=Linux Box", body, wantUM)
				}
			})
		}
	}
}

func TestLocalizeErrorJSONReLocalizesUserMessage(t *testing.T) {
	rec := httptest.NewRecorder()
	Call(WithMachine(langWriter{rec, i18n.ZhHans}, "Studio"), errors.New("boom"))
	raw := rec.Body.Bytes()

	enRaw := LocalizeErrorJSON(i18n.En, raw)
	var enBody map[string]any
	if err := json.Unmarshal(enRaw, &enBody); err != nil {
		t.Fatal(err)
	}
	wantEN := i18n.T(i18n.En, "apierr-apierr.computer_failed", i18n.Args{"machine": "Studio"})
	if enBody["user_message"] != wantEN || enBody["machine_name"] != "Studio" {
		t.Fatalf("enBody = %v, want user_message=%q", enBody, wantEN)
	}

	jaRaw := LocalizeErrorJSON(i18n.Ja, enRaw)
	var jaBody map[string]any
	if err := json.Unmarshal(jaRaw, &jaBody); err != nil {
		t.Fatal(err)
	}
	wantJA := i18n.T(i18n.Ja, "apierr-apierr.computer_failed", i18n.Args{"machine": "Studio"})
	if jaBody["user_message"] != wantJA || jaBody["machine_name"] != "Studio" {
		t.Fatalf("jaBody = %v, want user_message=%q", jaBody, wantJA)
	}
}

func TestWithMachinePreservesLangAndNoteError(t *testing.T) {
	rec := httptest.NewRecorder()
	noter := &machineNotingWriter{ResponseWriter: langWriter{rec, i18n.En}}
	w := WithMachine(noter, "Laptop")

	Call(w, ErrOffline)
	if noter.notedStatus != http.StatusServiceUnavailable {
		t.Fatalf("notedStatus = %d, want 503", noter.notedStatus)
	}
	want := i18n.T(i18n.En, "apierr-apierr.computer_offline", i18n.Args{"machine": "Laptop"})
	if noter.notedBody["user_message"] != want || noter.notedBody["machine_name"] != "Laptop" {
		t.Fatalf("notedBody = %v, want user_message=%q", noter.notedBody, want)
	}
}
