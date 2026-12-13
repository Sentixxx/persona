package nodesign

import (
	"runtime"

	"github.com/nwverse/persona/server/internal/update"
)

func FromFile(program string) (*update.MacSigner, error) {
	if runtime.GOOS != "darwin" {
		return nil, nil
	}
	config, err := update.LoadMacSign(update.MacSignPath())
	if err != nil {
		return nil, err
	}
	return update.NewMacSigner(config, program), nil
}
