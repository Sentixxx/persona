package treehibernate

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Every node ReconcileHibernationsOnMachine acts on passes the payload prefilter, however the payload was written.
func TestHibernationReconcileCandidateIsASuperset(t *testing.T) {
	for _, n := range []proto.SessionTreeNode{
		{MachineID: "m", SessionID: "a", Hibernating: true},
		{MachineID: "m", SessionID: "b", Hibernated: true, HandoverPending: true},
		{MachineID: "m", SessionID: "c", Hibernating: true, Hibernated: true, State: proto.SessionTreeStateCompleted},
	} {
		raw, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		var indented bytes.Buffer // jsonb's text form puts a space after each colon
		if err := json.Indent(&indented, raw, "", " "); err != nil {
			t.Fatal(err)
		}
		for _, meta := range [][]byte{raw, indented.Bytes()} {
			if !hibernationReconcileCandidate(meta) {
				t.Fatalf("payload %s skipped", meta)
			}
		}
	}
	for _, meta := range []string{
		`{"machine_id":"m","session_id":"s","hiber\u006eating":true}`,
		`{"machine_id":"m","session_id":"s","HIBERNATING":true}`,
		`{"machine_id":"m","session_id":"s","Hibernated":true,"Handover_Pending":true}`,
	} {
		var n proto.SessionTreeNode
		if err := json.Unmarshal([]byte(meta), &n); err != nil || !(n.Hibernating || n.HandoverPending) {
			t.Fatalf("fixture %s does not decode with a flag: %+v, %v", meta, n, err)
		}
		if !hibernationReconcileCandidate([]byte(meta)) {
			t.Fatalf("payload %s skipped though it decodes with a flag", meta)
		}
	}
	plain, _ := json.Marshal(proto.SessionTreeNode{MachineID: "m", SessionID: "d", Title: `says "hibernating\" in text`})
	if hibernationReconcileCandidate(plain) {
		// Harmless (it is decoded and filtered), but a plain node should normally be skipped.
		t.Logf("plain payload with the word in a string matched: %s", plain)
	}
	idle, _ := json.Marshal(proto.SessionTreeNode{MachineID: "m", SessionID: "e", Title: "idle"})
	if hibernationReconcileCandidate(idle) {
		t.Fatalf("a node with neither flag was decoded: %s", idle)
	}
}
