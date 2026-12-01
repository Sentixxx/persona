package assistantwire

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// The capture contracts keep their named types (typed core, #15397): assigning a field back to plain string breaks
// this file at compile time, and every named type stays a string on the wire.
var (
	_ CaptureID        = Capture{}.ID
	_ CaptureClientID  = Capture{}.ClientID
	_ CaptureKind      = Capture{}.Kind
	_ CaptureStatus    = Capture{}.Status
	_ CaptureClientID  = CaptureCreate{}.ClientID
	_ CaptureKind      = CaptureCreate{}.Kind
	_ CaptureID        = CaptureAccepted{}.ID
	_ CaptureStatus    = CaptureAccepted{}.Status
	_ CaptureFiledKind = CaptureFiledTo{}.Kind
)

func TestCaptureNamedTypesAreStrings(t *testing.T) {
	for _, v := range []any{CaptureID(""), CaptureClientID(""), CaptureKind(""), CaptureStatus(""), CaptureFiledKind("")} {
		if reflect.TypeOf(v).Kind() != reflect.String {
			t.Errorf("%T is not a string on the wire", v)
		}
	}
}

func TestCaptureEnumValid(t *testing.T) {
	for _, k := range []CaptureKind{CaptureKindText, CaptureKindURL, CaptureKindVoice} {
		if !k.Valid() {
			t.Errorf("kind %q must be valid", k)
		}
	}
	for _, k := range []CaptureKind{"", "image", "TEXT", "future_kind"} {
		if k.Valid() {
			t.Errorf("kind %q must not be valid", k)
		}
	}
	for _, s := range []CaptureStatus{CaptureNew, CaptureSorted, CaptureFiled, CaptureDismissed, CaptureFailed} {
		if !s.Valid() {
			t.Errorf("status %q must be valid", s)
		}
	}
	for _, s := range []CaptureStatus{"", "lost", "NEW", "future_status"} {
		if s.Valid() {
			t.Errorf("status %q must not be valid", s)
		}
	}
	if !CaptureFiledKindSpaceFile.Valid() {
		t.Error("space_file must be valid")
	}
	for _, k := range []CaptureFiledKind{"", "file", "SPACE_FILE", "future_file_kind"} {
		if k.Valid() {
			t.Errorf("filed-to kind %q must not be valid", k)
		}
	}
}

// The exact bytes of a fully populated capture: field order, JSON tag names and values are all locked here.
func TestCaptureWireBytesRoundTrip(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	original := Capture{
		ID: "cap_qa0001", ClientID: "qa-device-0001", CreatedAt: at, Source: CaptureSourceWatch,
		Kind: CaptureKindVoice, Text: "qa: a placeholder note", URL: "https://example.com/qa",
		SpaceHint: "qa-plain", Status: CaptureNew,
		Sort: &CaptureSort{Track: "qa-plain", Action: "keep", Title: "QA title", Deep: true, Confidence: 0.5,
			Model: "qa-model", At: at, AutoFile: true},
		FiledTo:    &CaptureFiledTo{Kind: CaptureFiledKindSpaceFile, Track: "qa-plain", Ref: "inbox/qa.md"},
		Categories: []string{"qa"}, Tagged: true,
	}
	want := `{"id":"cap_qa0001","client_id":"qa-device-0001","created_at":"2026-01-02T03:04:05Z","source":"watch",` +
		`"kind":"voice","text":"qa: a placeholder note","url":"https://example.com/qa","space_hint":"qa-plain",` +
		`"status":"new","sort":{"track":"qa-plain","action":"keep","title":"QA title","deep":true,"confidence":0.5,` +
		`"model":"qa-model","at":"2026-01-02T03:04:05Z","auto_file":true},` +
		`"filed_to":{"kind":"space_file","track":"qa-plain","ref":"inbox/qa.md"},"categories":["qa"],"tagged":true}`
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != want {
		t.Fatalf("marshal = %s\nwant    %s", raw, want)
	}
	var decoded Capture
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != want {
		t.Errorf("round trip = %s\nwant        %s", again, want)
	}
}

// Values a newer peer made up decode without error, are not Valid, and marshal back to the very same bytes.
func TestCaptureUnknownValuesRoundTrip(t *testing.T) {
	const raw = `{"id":"cap_future","client_id":"qa-device-0002","created_at":"2026-01-02T03:04:05Z",` +
		`"source":"future_source","kind":"future_kind","text":"qa: a placeholder","status":"future_status",` +
		`"filed_to":{"kind":"future_file_kind","ref":"inbox/qa.md"},"categories":[],"tagged":false}`
	var c Capture
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	if c.Kind.Valid() || c.Status.Valid() || c.FiledTo == nil || c.FiledTo.Kind.Valid() {
		t.Errorf("unknown values must decode but not be Valid: %+v", c)
	}
	if c.Kind != CaptureKind("future_kind") || c.Status != CaptureStatus("future_status") ||
		c.FiledTo.Kind != CaptureFiledKind("future_file_kind") {
		t.Errorf("unknown values must keep their raw strings: %+v", c)
	}
	out, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != raw {
		t.Errorf("round trip = %s\nwant        %s", out, raw)
	}
}

func TestCaptureCreateAndAcceptedBytes(t *testing.T) {
	create := CaptureCreate{ClientID: "qa-device-0003", Source: CaptureSourceWeb, Kind: CaptureKindURL, URL: "https://example.com/qa"}
	raw, err := json.Marshal(create)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"client_id":"qa-device-0003","source":"web","kind":"url","url":"https://example.com/qa"}`; string(raw) != want {
		t.Errorf("create = %s, want %s", raw, want)
	}
	const unknown = `{"client_id":"qa-device-0004","source":"web","kind":"future_kind","text":"qa: a placeholder"}`
	var in CaptureCreate
	if err := json.Unmarshal([]byte(unknown), &in); err != nil {
		t.Fatal(err)
	}
	if in.Kind.Valid() {
		t.Errorf("an unknown create kind must not be Valid: %+v", in)
	}
	out, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != unknown {
		t.Errorf("create round trip = %s, want %s", out, unknown)
	}
	accepted := CaptureAccepted{ID: "cap_qa0003", Status: CaptureNew}
	raw, err = json.Marshal(accepted)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"id":"cap_qa0003","status":"new"}`; string(raw) != want {
		t.Errorf("accepted = %s, want %s", raw, want)
	}
	duplicate := CaptureAccepted{ID: "cap_qa0003", Status: CaptureFiled, Duplicate: true}
	raw, err = json.Marshal(duplicate)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"id":"cap_qa0003","status":"filed","duplicate":true}`; string(raw) != want {
		t.Errorf("duplicate = %s, want %s", raw, want)
	}
}
