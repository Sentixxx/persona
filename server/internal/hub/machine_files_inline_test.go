package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type machineFileInlineNode struct {
	data     []byte
	mime     string
	name     string
	requests []proto.MachineFileChunkRequest
}

func (n *machineFileInlineNode) mount(t *testing.T) *http.ServeMux {
	t.Helper()
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "m1", Name: "workstation"})
	h.byID["m1"] = m

	toNode, nodeIn := io.Pipe()
	toHub, hubIn := io.Pipe()
	hubPeer, nodePeer := rpc.New("h", nodeIn), rpc.New("n", hubIn)
	nodePeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != proto.MethodMachineFilesChunk {
			return nil, errors.New("unexpected method " + method)
		}
		var req proto.MachineFileChunkRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		n.requests = append(n.requests, req)
		name := n.name
		if name == "" {
			name = "sample.bin"
		}
		out := proto.MachineFileChunkResponse{
			Path:          req.Path,
			CanonicalPath: req.Path,
			Name:          name,
			Size:          int64(len(n.data)),
			Mime:          n.mime,
			ModTime:       time.Unix(1700000000, 0).UTC(),
			Revision:      "rev-inline-1",
			Offset:        req.Offset,
		}
		if req.Length > 0 {
			end := min(int64(len(n.data)), req.Offset+int64(req.Length))
			out.Data = n.data[req.Offset:end]
		}
		return out, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	go hubPeer.Serve(ctx, toHub)
	go nodePeer.Serve(ctx, toNode)
	m.mu.Lock()
	m.peer = hubPeer
	m.mu.Unlock()
	t.Cleanup(func() {
		cancel()
		_ = toNode.Close()
		_ = toHub.Close()
		hubPeer.Close(rpc.ErrClosed)
	})

	mux := http.NewServeMux()
	h.machineFileRoutes(mux)
	return mux
}

func TestMachineFilesDownloadInlineDispositionAndSandbox(t *testing.T) {
	for _, tc := range []struct {
		label       string
		mime        string
		name        string
		query       string
		wantCT      string
		disposition string
		sandbox     bool
	}{
		{"video inline", "video/mp4", "clip.mp4", "&inline=1", "video/mp4", "inline", true},
		{"video default attachment", "video/mp4", "clip.mp4", "", "video/mp4", "attachment", true},
		{"audio inline", "audio/mpeg", "track.mp3", "&inline=1", "audio/mpeg", "inline", true},
		{"image inline", "image/png", "photo.png", "&inline=1", "image/png", "inline", true},
		{"svg inline stays sandboxed", "image/svg+xml", "icon.svg", "&inline=1", "image/svg+xml", "inline", true},
		{"pdf inline drops sandbox", "APPLICATION/PDF; foo=bar", "report.pdf", "&inline=1", "application/pdf", "inline", false},
		{"pdf attachment stays sandboxed", "application/pdf", "report.pdf", "", "application/pdf", "attachment", true},
		{"html never inline", "text/html", "page.html", "&inline=1", "text/html", "attachment", true},
		{"binary never inline", "application/octet-stream", "archive.bin", "&inline=1", "application/octet-stream", "attachment", true},
		{"smuggled mime falls back", "image/png, text/html", "fake.png", "&inline=1", "application/octet-stream", "attachment", true},
		{"empty mime falls back", "", "unknown", "&inline=1", "application/octet-stream", "attachment", true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			mux := (&machineFileInlineNode{data: []byte{1, 2, 3, 4}, mime: tc.mime, name: tc.name}).mount(t)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/m1/files/download?path=/srv/media/"+tc.name+tc.query, nil))
			h := rec.Header()
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d headers=%v", rec.Code, h)
			}
			if got := h.Get("Content-Type"); got != tc.wantCT {
				t.Fatalf("Content-Type=%q want %q", got, tc.wantCT)
			}
			if got := h.Get("Content-Disposition"); got != tc.disposition && !strings.HasPrefix(got, tc.disposition+";") {
				t.Fatalf("Content-Disposition=%q want prefix %q", got, tc.disposition)
			}
			if got := h.Get("Content-Security-Policy") == "sandbox"; got != tc.sandbox {
				t.Fatalf("sandbox=%v want %v (CSP=%q)", got, tc.sandbox, h.Get("Content-Security-Policy"))
			}
			if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("X-Content-Type-Options=%q want nosniff", got)
			}
		})
	}
}

func TestMachineFilesDownloadInlineRangeSeek(t *testing.T) {
	data := bytes.Repeat([]byte{0x00, 0x01, 0x02, 0x03}, (proto.MachineFileDownloadChunkBytes/2)+31)
	node := &machineFileInlineNode{data: data, mime: "video/mp4", name: "demo.mp4"}
	mux := node.mount(t)

	for _, tc := range []struct {
		name      string
		rangeHdr  string
		want      []byte
		wantRange string
	}{
		{
			name:      "safari probe bytes=0-1",
			rangeHdr:  "bytes=0-1",
			want:      data[:2],
			wantRange: "bytes 0-1/" + strconv.Itoa(len(data)),
		},
		{
			name:      "mid-file seek",
			rangeHdr:  "bytes=1000-1031",
			want:      data[1000:1032],
			wantRange: "bytes 1000-1031/" + strconv.Itoa(len(data)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(node.requests)
			req := httptest.NewRequest("GET", "/api/v1/machines/m1/files/download?path=/srv/media/demo.mp4&inline=1", nil)
			req.Header.Set("Range", tc.rangeHdr)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusPartialContent {
				t.Fatalf("status=%d want 206", rec.Code)
			}
			if !bytes.Equal(rec.Body.Bytes(), tc.want) {
				t.Fatalf("body mismatch: got %d bytes want %d", rec.Body.Len(), len(tc.want))
			}
			if got := rec.Header().Get("Content-Range"); got != tc.wantRange {
				t.Fatalf("Content-Range=%q want %q", got, tc.wantRange)
			}
			if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
				t.Fatalf("Accept-Ranges=%q want bytes", got)
			}
			if got := rec.Header().Get("Content-Type"); got != "video/mp4" {
				t.Fatalf("Content-Type=%q want video/mp4", got)
			}
			if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "inline;") {
				t.Fatalf("Content-Disposition=%q want inline", got)
			}
			// Metadata fetch + single bounded chunk fetch; never reads whole multi-chunk file.
			if added := len(node.requests) - before; added != 2 {
				t.Fatalf("expected 2 RPC calls (metadata + 1 bounded chunk), got %d", added)
			}
		})
	}
}
