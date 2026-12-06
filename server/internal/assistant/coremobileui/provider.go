// Package coremobileui serves Persona Core's Session Tree, Projects, and Execution
// Pools directly to official iOS, Android, and macOS Persona apps via declarative
// UI slots under extmgr.CoreMobileExtension ("-core-mobile"), with zero external
// child process or sandbox dependency.
//
//persona:layer application
package coremobileui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	uiSessionTree     = "session-tree"
	uiProjects        = "projects"
	uiExecutionPools  = "execution-pools"
	uiSessionOverview = "session-overview"
)

// Provider implements extmgr.CoreMobile by calling the manager's own HTTP handler
// in-memory with owner role headers, keeping mobile views decoupled from Core's
// internal storage and kernel types.
type Provider struct {
	handler func() http.Handler
}

// New returns an in-process CoreMobile UI provider backed by handler.
func New(handler func() http.Handler) *Provider {
	return &Provider{handler: handler}
}

func (p *Provider) Places(_ context.Context, lang i18n.Lang, placement, _ string) []extmgr.UIPlace {
	l := isZhLang(lang)
	extName := txtExtName.in(l)
	all := []extmgr.UIPlace{
		{
			Extension:     extmgr.CoreMobileExtension,
			ExtensionName: extName,
			ID:            uiSessionTree,
			Title:         txtSessionTree.in(l),
			Placement:     "nav_page",
			Size:          "full",
			Icon:          "branch",
		},
		{
			Extension:     extmgr.CoreMobileExtension,
			ExtensionName: extName,
			ID:            uiProjects,
			Title:         txtProjects.in(l),
			Placement:     "nav_page",
			Size:          "full",
			Icon:          "folder",
		},
		{
			Extension:     extmgr.CoreMobileExtension,
			ExtensionName: extName,
			ID:            uiExecutionPools,
			Title:         txtExecutionPools.in(l),
			Placement:     "nav_page",
			Size:          "full",
			Icon:          "gauge",
		},
		{
			Extension:     extmgr.CoreMobileExtension,
			ExtensionName: extName,
			ID:            uiSessionOverview,
			Title:         txtSessionTree.in(l),
			Placement:     "overview_card",
			Size:          "compact",
			Opens:         uiSessionTree,
		},
	}
	if placement == "" {
		return all
	}
	out := make([]extmgr.UIPlace, 0, len(all))
	for _, pl := range all {
		if pl.Placement == placement || (extension.FullPage(placement) && extension.FullPage(pl.Placement)) {
			out = append(out, pl)
		}
	}
	return out
}

func (p *Provider) UI(ctx context.Context, lang i18n.Lang, ui string, in wire.UIRequest) (extension.ActionResult, error) {
	l := isZhLang(lang)
	if p == nil || p.handler == nil || p.handler() == nil {
		return extension.ActionResult{}, &extmgr.PagesError{
			Status: http.StatusServiceUnavailable,
			Code:   "unavailable",
			Err:    errors.New(txtServiceUnavailable.in(l)),
		}
	}

	var (
		res extension.ActionResult
		err error
	)
	switch ui {
	case uiSessionTree:
		if strings.TrimSpace(in.Action) != "" {
			res, err = p.actSessionTree(ctx, l, in)
		} else {
			var v *wire.View
			v, err = p.renderSessionTree(ctx, l, in.State)
			res = extension.ActionResult{View: v}
		}
	case uiProjects:
		if strings.TrimSpace(in.Action) != "" {
			res, err = p.actProjects(ctx, l, in)
		} else {
			var v *wire.View
			v, err = p.renderProjects(ctx, l, in.State)
			res = extension.ActionResult{View: v}
		}
	case uiExecutionPools:
		if strings.TrimSpace(in.Action) != "" {
			res, err = p.actExecutionPools(ctx, l, in)
		} else {
			var v *wire.View
			v, err = p.renderExecutionPools(ctx, l, in.State)
			res = extension.ActionResult{View: v}
		}
	case uiSessionOverview:
		var v *wire.View
		v, err = p.renderSessionOverview(ctx, l)
		res = extension.ActionResult{View: v}
	default:
		return extension.ActionResult{}, &extmgr.PagesError{
			Status: http.StatusNotFound,
			Code:   "not_found",
			Err:    fmt.Errorf("unknown core mobile ui %q", ui),
		}
	}
	if err != nil {
		return extension.ActionResult{}, err
	}
	if res.View != nil {
		if err := extension.CheckView(res.View); err != nil {
			return extension.ActionResult{}, fmt.Errorf("core mobile ui %s invalid view: %w", ui, err)
		}
	}
	return res, nil
}

func (p *Provider) doJSON(ctx context.Context, method, path string, query url.Values, body, out any) error {
	h := p.handler()
	if h == nil {
		return errors.New("assistant handler unavailable")
	}
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	resp := rec.Result()
	defer resp.Body.Close()

	raw := rec.Body.Bytes()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &apiErr)
		msg := strings.TrimSpace(apiErr.Message)
		if msg == "" {
			msg = strings.TrimSpace(apiErr.Error)
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return &extmgr.PagesError{
			Status: resp.StatusCode,
			Code:   strings.TrimSpace(apiErr.Error),
			Err:    errors.New(msg),
		}
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return nil
}

func decodeState(raw string, v any) {
	if strings.TrimSpace(raw) == "" {
		return
	}
	_ = json.Unmarshal([]byte(raw), v)
}

func encodeState(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
