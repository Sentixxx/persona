package modapi

import (
	"encoding/json"
	"testing"
)

func TestDefaultValidityAndHelper(t *testing.T) {
	for _, tc := range []struct {
		raw        Default
		valid      bool
		defaultOff bool
	}{
		{"", true, false},
		{DefaultOn, true, false},
		{DefaultOff, true, true},
		{"sometimes", false, false},
		{"ON", false, false},
		{"true", false, false},
	} {
		if got := tc.raw.Valid(); got != tc.valid {
			t.Errorf("Default(%q).Valid() = %v, want %v", tc.raw, got, tc.valid)
		}
		info := Info{ID: "sample", API: API, Origin: OriginBuiltin, Default: tc.raw}
		if got := info.DefaultOff(); got != tc.defaultOff {
			t.Errorf("Info{Default:%q}.DefaultOff() = %v, want %v", tc.raw, got, tc.defaultOff)
		}
	}
}

func TestInfoDefaultJSON(t *testing.T) {
	var offInfo Info
	if err := json.Unmarshal([]byte(`{"id":"execution-pools","api":1,"origin":"builtin","default":"off"}`), &offInfo); err != nil {
		t.Fatalf("unmarshal default off: %v", err)
	}
	if !offInfo.DefaultOff() || !offInfo.Default.Valid() {
		t.Fatalf("offInfo = %+v", offInfo)
	}
	var omitted Info
	if err := json.Unmarshal([]byte(`{"id":"briefing","api":1,"origin":"builtin"}`), &omitted); err != nil {
		t.Fatalf("unmarshal omitted default: %v", err)
	}
	if omitted.Default != "" || omitted.DefaultOff() || !omitted.Default.Valid() {
		t.Fatalf("omitted = %+v", omitted)
	}
}
