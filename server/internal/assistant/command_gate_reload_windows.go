//go:build windows

package assistant

import "os"

func notifyCommandGateReloadSignals(chan<- os.Signal) {}
