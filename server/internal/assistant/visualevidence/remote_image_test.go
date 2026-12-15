package visualevidence

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestReadTaskImageRequiresBoundRootOnEveryChunk(t *testing.T) {
	const root = "/workspace"
	const path = root + "/shot.png"
	for _, test := range []struct {
		name    string
		code    string
		failure error
	}{
		{"old node", CodeInvalidPath, nil},
		{"unverified chunk", CodeInvalidFormat, nil},
		{"missing", CodeNotFound, &rpc.Error{Code: proto.CodeNotFound, Message: path}},
		{"denied", CodeInvalidPath, errors.New(path)},
		{"offline", CodeRemoteUnavailable, &rpc.Error{Code: "machine_offline", Message: path}},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests := 0
			call := func(ctx context.Context, machine, method string, params, result any) error {
				requests++
				request := params.(proto.FileChunkRequest)
				if request.EvidenceRoot != root || request.Path != path || machine != "box" || method != "file.chunk" {
					t.Fatal("missing task workspace binding")
				}
				*result.(*proto.FileChunk) = proto.FileChunk{RootChecked: test.name != "old node" && requests == 1, Revision: "rev", Size: 1}
				return test.failure
			}
			data, code, err := ReadTaskImage(t.Context(), "box", root, path, call)
			if err == nil || data != nil || strings.Contains(err.Error(), path) || code != test.code {
				t.Fatalf("unexpected error %v, code %s", err, code)
			}
			if test.name == "old node" && requests != 1 {
				t.Fatal("read bytes without a workspace check")
			}
		})
	}
}
