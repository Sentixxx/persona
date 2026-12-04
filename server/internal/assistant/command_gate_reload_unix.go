//go:build !windows

package assistant

import (
	"os"
	"os/signal"
	"syscall"
)

func notifyCommandGateReloadSignals(ch chan<- os.Signal) {
	signal.Notify(ch, syscall.SIGHUP)
}
