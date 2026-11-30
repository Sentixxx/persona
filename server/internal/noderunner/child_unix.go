//go:build !windows

package noderunner

import (
	"os/exec"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// CommandSpec copies a prepared runtime command without inheriting node pipes.
func CommandSpec(cmd *exec.Cmd) runnerproto.Child {
	return runnerproto.Child{Argv: append([]string{cmd.Path}, cmd.Args[1:]...), Env: cmd.Env, Cwd: cmd.Dir}
}
func applyCommandLine(cmd *exec.Cmd, line string) {}
