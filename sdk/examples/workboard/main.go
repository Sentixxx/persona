// Workboard is a standalone Persona extension that organizes Projects (each owning its topology zone, per-machine
// working directories, and default pool), Kanban Issues, standalone or Issue-aggregated Sessions, and polymorphic
// resource artifacts (MR/PR, doc, branch, link, note) outside Persona Core.
package main

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var manifest []byte

func main() { ext.Main(program(&app{now: time.Now})) }

func program(a *app) ext.Program {
	var m struct{ ID, Version string }
	_ = json.Unmarshal(manifest, &m)
	p := ext.Program{
		ID:       m.ID,
		Version:  m.Version,
		Manifest: manifest,
		Init:     a.init,
		UI:       map[string]ext.Page{"workboard": {Render: a.home, Action: a.act}},
	}
	if ext.Env().Socket != "" {
		p.HTTP = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.routes().ServeHTTP(w, r) })
	}
	return p
}
