package visualevidence

import (
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/nwverse/persona/server/internal/assistant/localimage"
	"github.com/nwverse/persona/server/internal/proto"
)

// DeviceCall is the manager-to-node RPC seam used by ReadTaskImage.
type DeviceCall func(ctx context.Context, machine, method string, params, out any) error

// ReadTaskImage streams one already-contained image from a task-bound node, enforcing the same
// 5 MiB cap and magic-byte validation as local reads. Transport failures carry stable codes.
func ReadTaskImage(ctx context.Context, machine, root, filename string, call DeviceCall) ([]byte, string, error) {
	const maxBytes = int64(localimage.MaxBytes)
	if machine == "" || path.Clean(filename) != filename || !StrictlyUnderAny(filename, []string{root}) {
		return nil, CodeInvalidPath, errors.New("image outside workspace")
	}
	var head proto.FileChunk
	if err := call(ctx, machine, "file.chunk", proto.FileChunkRequest{Path: filename, EvidenceRoot: root}, &head); err != nil {
		return nil, RemoteReadCode(ctx, err), errors.New("image unavailable")
	}
	if !head.RootChecked || head.Revision == "" {
		return nil, CodeInvalidPath, errors.New("workspace check unavailable")
	}
	if head.Size <= 0 {
		return nil, CodeInvalidFormat, errors.New("image file is empty")
	}
	if head.Size > maxBytes {
		return nil, CodeTooLarge, fmt.Errorf("image exceeds %d bytes", maxBytes)
	}
	data := make([]byte, 0, min(head.Size, int64(proto.FileDownloadChunkBytes)))
	for int64(len(data)) < head.Size {
		var chunk proto.FileChunk
		remaining := head.Size - int64(len(data))
		req := proto.FileChunkRequest{Path: filename, EvidenceRoot: root, Offset: int64(len(data)),
			Length: int(min(int64(proto.FileDownloadChunkBytes), remaining)), Revision: head.Revision}
		if err := call(ctx, machine, "file.chunk", req, &chunk); err != nil {
			return nil, RemoteReadCode(ctx, err), errors.New("image unavailable")
		}
		if !chunk.RootChecked || chunk.Offset != req.Offset || chunk.Size != head.Size || chunk.Revision != head.Revision || len(chunk.Data) == 0 {
			return nil, CodeInvalidFormat, errors.New("invalid image stream")
		}
		if int64(len(chunk.Data)) > maxBytes-int64(len(data)) || int64(len(chunk.Data)) > remaining {
			return nil, CodeTooLarge, errors.New("image exceeded size limit while reading")
		}
		data = append(data, chunk.Data...)
	}
	if !localimage.Valid(ctx, data) {
		return nil, CodeInvalidFormat, errors.New("invalid image data")
	}
	return data, "", nil
}
