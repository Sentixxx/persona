package extmgr

import (
	"testing"
	"time"
)

func TestOwnerUITokens(t *testing.T) {
	var tokens ownerUITokens
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	a := tokens.issue("ext-a", now)
	if a == "" || a == tokens.issue("ext-a", now) {
		t.Fatal("tokens must be distinct")
	}
	if tokens.consume("ext-b", a, now) {
		t.Fatal("another extension spent the token")
	}
	if !tokens.consume("ext-a", a, now.Add(ownerUITokenTTL-time.Second)) {
		t.Fatal("a fresh token was refused")
	}
	if tokens.consume("ext-a", a, now) {
		t.Fatal("a token was used twice")
	}
	late := tokens.issue("ext-a", now)
	if tokens.consume("ext-a", late, now.Add(ownerUITokenTTL)) {
		t.Fatal("an expired token was accepted")
	}
	if tokens.consume("ext-a", "", now) {
		t.Fatal("an empty token was accepted")
	}
}
