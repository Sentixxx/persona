//go:build unix

package forgecli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

const processGroupsSupported = true

func runGroup(ctx context.Context, cmd *exec.Cmd) error {
	cmd.SysProcAttr = osproc.GroupAttr()
	kill := sync.OnceValue(func() error {
		if err := osproc.StopGroup(cmd.Process.Pid, true); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	})
	cmd.Cancel = kill
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	// CommandContext may stop watching when the leader exits, even while
	// descendants hold its pipes. Keep the deadline armed until Wait drains them.
	killed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = kill()
		close(killed)
	})
	err := cmd.Wait()
	if !stop() {
		<-killed
	}
	_ = kill()
	return err
}
