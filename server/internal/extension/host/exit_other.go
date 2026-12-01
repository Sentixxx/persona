//go:build windows

package host

import (
	"errors"
	"os/exec"

	"github.com/nwverse/persona/server/internal/i18n"
)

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

func classifyChildExit(waitErr error) error {
	if waitErr == nil {
		return i18n.ErrEnglish("extension-status.exited")
	}
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) && exit.ExitCode() == 137 {
		return &childExitError{
			Signal:       "SIGKILL",
			SuspectedOOM: true,
			Message:      i18n.ErrEnglish("extension-status.killed_oom", i18n.Args{"signal": "SIGKILL"}),
			Cause:        waitErr,
		}
	}
	return waitErr
}
