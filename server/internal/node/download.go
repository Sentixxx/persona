package node

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// errFileChanged: the file is not at the revision a download (or a transfer) pinned. The message is what older hubs
// show; the code lets a transfer say so in its own words (docs/protocol/file-transfer.md).
var errFileChanged = &rpc.Error{Code: proto.CodeFileChanged, Message: "file changed during download; reopen it to try again"}

func (n *Node) readFileChunk(p proto.FileChunkRequest) (*proto.FileChunk, error) {
	if p.Offset < 0 || p.Length < 0 || p.Length > proto.FileDownloadChunkBytes {
		return nil, fmt.Errorf("invalid file chunk range")
	}
	path, f, st, err := n.openDownload(p.Path, p.Cwd, p.EvidenceRoot)
	if err != nil {
		if p.EvidenceRoot != "" {
			return nil, &rpc.Error{Code: proto.CodeNotFound, Message: "image unavailable"}
		}
		return nil, err
	}
	defer f.Close()
	revision := fileRevision(st)
	if p.Revision != "" && p.Revision != revision {
		return nil, errFileChanged
	}
	if p.Offset > st.Size() {
		return nil, fmt.Errorf("offset is outside the file")
	}
	out := &proto.FileChunk{Path: path, Name: filepath.Base(path), Size: st.Size(),
		Modified: st.ModTime(), Revision: revision, Offset: p.Offset}
	if p.EvidenceRoot != "" {
		out.RootChecked, out.Path, out.Name = true, "", ""
	}
	if p.Length == 0 { // the first call, for what the hub sends as Content-Type: sniff when the name says nothing
		out.Mime = fileMime(path, readHead(f))
		return out, nil
	}
	out.Data = make([]byte, min(int64(p.Length), st.Size()-p.Offset))
	nr, err := f.ReadAt(out.Data, p.Offset)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if nr != len(out.Data) {
		return nil, io.ErrUnexpectedEOF
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return nil, errFileChanged
	}
	return out, nil
}

// openRegular opens a regular file a client asked for by its conversation path (download, thumbnail), following
// links but never into iCloud Drive or a secret (pathguard.go). path is the resolved path before links. A file that is
// not there is not_found (readMissing) here, not in its callers: a thumbnail's or a conversion's own tools may fail
// with fs.ErrNotExist about something else.
func (n *Node) openRegular(asked, cwd string) (path string, f *os.File, st os.FileInfo, err error) {
	return n.openDownload(asked, cwd, "")
}

func (n *Node) openDownload(asked, cwd, evidenceRoot string) (path string, f *os.File, st os.FileInfo, err error) {
	path = n.resolvePath(asked, cwd)
	if path == "" {
		return "", nil, nil, fmt.Errorf("path cannot be resolved")
	}
	resolved, err := n.realPath(absPath(path))
	if err != nil {
		return "", nil, nil, readMissing(explainDenied(path, n.home, err))
	}
	before, err := os.Stat(resolved)
	if err != nil {
		return "", nil, nil, readMissing(explainDenied(path, n.home, err))
	}
	if !before.Mode().IsRegular() {
		return "", nil, nil, fmt.Errorf("only regular files can be downloaded")
	}
	if evidenceRoot != "" {
		root, err := n.realPath(evidenceRoot)
		if err != nil || filepath.Dir(root) == root {
			return "", nil, nil, fmt.Errorf("invalid workspace")
		}
		rel, err := filepath.Rel(root, resolved)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			return "", nil, nil, fmt.Errorf("image outside workspace")
		}
		dir, err := os.OpenRoot(root)
		if err != nil {
			return "", nil, nil, err
		}
		defer dir.Close()
		f, err = openKnowledgeFile(dir, rel)
		if err != nil {
			return "", nil, nil, err
		}
	} else if f, err = os.Open(resolved); err != nil {
		return "", nil, nil, readMissing(explainDenied(path, n.home, err))
	}
	if st, err = f.Stat(); err != nil {
		f.Close()
		return "", nil, nil, err
	}
	if !st.Mode().IsRegular() || evidenceRoot != "" && !os.SameFile(before, st) {
		f.Close()
		return "", nil, nil, fmt.Errorf("only regular files can be downloaded")
	}
	return path, f, st, nil
}
