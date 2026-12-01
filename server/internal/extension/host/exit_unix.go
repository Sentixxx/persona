//go:build !windows

package host

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/i18n"
)

// childExitError carries structured signal/OOM exit diagnostics while keeping Error() human-readable and localizable.
type childExitError struct {
	Signal       string
	SuspectedOOM bool
	Message      error
	Cause        error
}

func (e *childExitError) Error() string {
	if e.Message != nil {
		return e.Message.Error()
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return "exited"
}

func (e *childExitError) Unwrap() []error {
	var out []error
	if e.Message != nil {
		out = append(out, e.Message)
	}
	if e.Cause != nil {
		out = append(out, e.Cause)
	}
	return out
}

// classifyChildExit inspects a child's waitErr to distinguish external SIGKILL / suspected OOM
// (including exit code 137 propagated by __sandbox-run when its child was SIGKILLed) from ordinary exits.
func classifyChildExit(waitErr error) error {
	if waitErr == nil {
		return i18n.ErrEnglish("extension-status.exited")
	}
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) {
		if st, ok := exit.Sys().(syscall.WaitStatus); ok && st.Signaled() {
			sig := st.Signal()
			name := unixSignalName(sig)
			if sig == syscall.SIGKILL {
				return &childExitError{
					Signal:       name,
					SuspectedOOM: true,
					Message:      i18n.ErrEnglish("extension-status.killed_oom", i18n.Args{"signal": name}),
					Cause:        waitErr,
				}
			}
			return &childExitError{
				Signal:  name,
				Message: i18n.ErrEnglish("extension-status.killed_signal", i18n.Args{"signal": name}),
				Cause:   waitErr,
			}
		}
		// __sandbox-run translates a child's fatal signal S into exit status 128+S (137 == 128+SIGKILL).
		if exit.ExitCode() == 128+int(syscall.SIGKILL) {
			return &childExitError{
				Signal:       "SIGKILL",
				SuspectedOOM: true,
				Message:      i18n.ErrEnglish("extension-status.killed_oom", i18n.Args{"signal": "SIGKILL"}),
				Cause:        waitErr,
			}
		}
	}
	return waitErr
}

func unixSignalName(sig syscall.Signal) string {
	switch sig {
	case syscall.SIGKILL:
		return "SIGKILL"
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGABRT:
		return "SIGABRT"
	case syscall.SIGSEGV:
		return "SIGSEGV"
	case syscall.SIGBUS:
		return "SIGBUS"
	case syscall.SIGINT:
		return "SIGINT"
	case syscall.SIGHUP:
		return "SIGHUP"
	default:
		s := strings.ToUpper(sig.String())
		if strings.HasPrefix(s, "SIG") {
			return s
		}
		return fmt.Sprintf("SIG%d", int(sig))
	}
}
