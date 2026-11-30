package extmgr

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSecretStoreErrorMapsSafeCodesWithoutLeakingRawText(t *testing.T) {
	const leaked = "TOP_SECRET_VALUE_SHOULD_NEVER_LEAVE_STDERR"
	for _, tc := range []struct {
		code     string
		wantCode string
		wantWord string
	}{
		{"locked", "locked", "locked or not authorized"},
		{"not_signed_in", "not_signed_in", "locked or not authorized"},
		{"op_missing", "op_missing", "not installed"},
		{"offline", "offline", "offline"},
		{"not_found", "not_found", "not found"},
		{"rate_limited", "rate_limited", "rate limit"},
		{"refused", "refused", "refused"},
		{"unknown_internal_code", "failed", "no secret values"},
	} {
		err := secretStoreError(&rpc.Error{Code: tc.code, Message: "op stderr: " + leaked})
		var se *SecretError
		if !errors.As(err, &se) {
			t.Fatalf("%s: want *SecretError, got %T (%v)", tc.code, err, err)
		}
		if se.Code != tc.wantCode {
			t.Errorf("%s: code = %q, want %q", tc.code, se.Code, tc.wantCode)
		}
		if !strings.Contains(se.Error(), tc.wantWord) {
			t.Errorf("%s: message %q missing %q", tc.code, se.Error(), tc.wantWord)
		}
		if strings.Contains(se.Error(), leaked) {
			t.Errorf("%s: message leaked raw provider text: %q", tc.code, se.Error())
		}
	}
	// Non-RPC errors still collapse to the fixed failed code without forwarding arbitrary error strings.
	if err := secretStoreError(errors.New("raw: " + leaked)); strings.Contains(err.Error(), leaked) {
		t.Fatalf("non-rpc error leaked raw text: %v", err)
	}
}
