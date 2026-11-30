package assistantwire

import (
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/kbwire"
)

const (
	// MethodKBPutDoc creates or updates a controlled knowledge-base document (kb.write).
	MethodKBPutDoc = "kb.put_doc"
	// MethodKBExtensionPutDoc is how the manager hands the assistant an extension's kb.put_doc in a
	// KBExtensionUpdate envelope naming the extension. Not on the extension allowlist.
	MethodKBExtensionPutDoc = "kb.extension_put_doc"
)

// KBExtensionPutDocMethod carries a kbwire.DocWrite in the manager's envelope.
var KBExtensionPutDocMethod = buswire.Method[KBExtensionUpdate, kbwire.DocWriteResult]{Name: MethodKBExtensionPutDoc}

func init() {
	Routes = append(Routes, "PUT /api/v1/kb/docs/{id}/content")
}
