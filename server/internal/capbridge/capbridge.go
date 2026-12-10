// Package capbridge serves workspace JSON from a Persona peer component.
//
//persona:layer application
package capbridge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/component"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	prefix           = "cap-workspace"
	api              = "/api/v1/" + prefix
	workspaceChanged = "cap.workspace.changed"
	poolsChanged     = "cap.pools.changed"
	treeChanged      = "cap.tree.changed"
)

// New prepares the workspace component. An empty layoutFile keeps layout changes in memory.
func New(hub, token, id, layoutFile string, backend Backend, options ...component.Option) (*component.Component, error) {
	if backend == nil {
		return nil, errors.New("workspace backend is required")
	}
	layout, err := openLayout(layoutFile)
	if err != nil {
		return nil, err
	}
	b := &bridge{backend: backend, layout: layout}
	handler := b.routes()
	c, err := component.New(hub, token, declaration(id), languageHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The Hub strips incoming Persona headers and supplies the authenticated role.
		// The bridge's REST credential must never widen that caller's access.
		roles := r.Header.Values(extwire.HeaderRole)
		if len(roles) != 1 || roles[0] != "full" {
			apierr.WriteCode(w, http.StatusForbidden, "full_device_required", i18n.Err("cap-workspace.full_required"))
			return
		}
		handler.ServeHTTP(w, r)
	})), options...)
	if err != nil {
		return nil, err
	}
	b.broadcast, b.notify = c.Broadcast, c.Notify
	return c, nil
}

func declaration(id string) component.Declaration {
	entries := make([]component.UIEntry, 0, len(workspaceTabs))
	for _, tab := range workspaceTabs {
		entries = append(entries, component.UIEntry{
			ID: tab.Key, Title: label(i18n.En, tab.Title), Path: tab.Path, Order: tab.Order,
		})
	}
	return component.Declaration{
		ID: id, Prefixes: []string{prefix}, WSEvents: []string{workspaceChanged, poolsChanged, treeChanged},
		Capabilities: []string{"workspace_sdui_v1", "execution_pools", "session_tree"}, UIEntries: entries,
	}
}

type bridge struct {
	backend   Backend
	layout    *layoutStore
	broadcast func(string, any) error
	notify    func(context.Context, component.NotifyRequest) (component.NotifyResult, error)
}

func (b *bridge) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+api+"/manifest", b.manifest)
	mux.HandleFunc("PUT "+api+"/layout", b.updateLayout)
	mux.HandleFunc("GET "+api+"/ui/pools-strip", b.poolsStrip)
	mux.HandleFunc("GET "+api+"/ui/pools-page", b.poolsPage)
	mux.HandleFunc("GET "+api+"/ui/decisions-queue", b.decisions)
	mux.HandleFunc("GET "+api+"/ui/tree-page", b.treePage)
	mux.HandleFunc("GET "+api+"/ui/tree-node/{id}", b.treeNode)
	mux.HandleFunc("POST "+api+"/actions/{domain}/{action}", b.action)
	mux.HandleFunc("GET "+api+"/pools", b.poolCatalog)
	mux.HandleFunc("PUT "+api+"/pools/{id}", b.writePool)
	mux.HandleFunc("DELETE "+api+"/pools/{id}", b.writePool)
	mux.HandleFunc("GET "+api+"/tree", b.readTree)
	mux.HandleFunc("POST "+api+"/tree/roots", b.writeTree)
	mux.HandleFunc("PUT "+api+"/tree/config", b.writeTree)
	mux.HandleFunc("PUT "+api+"/tree/state", b.writeTree)
	mux.HandleFunc("DELETE "+api+"/tree", b.writeTree)
	return mux
}

type languageWriter struct {
	http.ResponseWriter
	lang i18n.Lang
}

func (w languageWriter) Lang() i18n.Lang { return w.lang }

func languageHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		lang := cmp.Or(i18n.Resolve(r.Header.Get(extwire.HeaderLang)), i18n.FromRequest(r), i18n.En)
		w.Header().Set("Content-Language", string(lang))
		next.ServeHTTP(languageWriter{w, lang}, r.WithContext(i18n.With(r.Context(), lang)))
	})
}

func label(lang i18n.Lang, key string) string {
	return i18n.T(lang, "cap-workspace."+key)
}

func (b *bridge) changed(topic string, payload any) {
	if b.broadcast != nil {
		if err := b.broadcast(topic, payload); err != nil {
			log.Printf("workspace broadcast %s: %v", topic, err)
		}
	}
}

func decode(w http.ResponseWriter, r *http.Request, target any) bool {
	body := http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(body)
	err := dec.Decode(target)
	if err == nil {
		if trailing := dec.Decode(new(json.RawMessage)); trailing != io.EOF {
			err = cmp.Or(trailing, errors.New("multiple JSON values"))
		}
	}
	if err != nil {
		status := http.StatusBadRequest
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		apierr.WriteCode(w, status, "invalid_body", i18n.Err("cap-workspace.invalid_body"))
	}
	return err == nil
}
