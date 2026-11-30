package extmgr

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// needsVolcModule is the extension its module provides, or skips the test in a build without the module.
func needsVolcModule(t *testing.T) builtinext.Volc {
	t.Helper()
	volc, ok := builtinext.VolcSpeech(moduleswitch.Set{})
	if !ok {
		t.Skip("the volc module is not in this build")
	}
	return volc
}

// Without the volc module compiled in, nothing registers it, nothing names it a transcription,
// and the assistant's settings tool knows no meetings switch of it.
func TestNoVolcWithoutItsModule(t *testing.T) {
	h := newTestManager(t)
	if _, ok := builtinext.VolcSpeech(moduleswitch.Set{}); ok {
		h.opts.Modules = moduleswitch.Off("volc")
	}
	h.store = newExtensionStore()
	startTestExtensions(t, h)
	if p := h.extensions.reg.Get("volc"); p != nil {
		t.Fatalf("%+v", p.Record)
	}
	if volcRef(h.modules()) != "" || isVolc(h.modules(), nil) || h.IsTranscriptionContribution("volc/volc") {
		t.Fatal("the extension is named without its module")
	}
}
