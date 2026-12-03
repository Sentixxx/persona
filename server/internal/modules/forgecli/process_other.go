//go:build !unix

package forgecli

import (
	"context"
	"errors"
	"os/exec"
)

const processGroupsSupported = false

func runGroup(context.Context, *exec.Cmd) error {
	return errors.New("process groups are unavailable")
}
