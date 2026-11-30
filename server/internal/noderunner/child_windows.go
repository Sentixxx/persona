package noderunner

import (
	"os/exec"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// CommandSpec preserves the MSYS shell quoting already prepared by the node.
func CommandSpec(cmd *exec.Cmd) runnerproto.Child {
	child := runnerproto.Child{Argv: append([]string{cmd.Path}, cmd.Args[1:]...), Env: cmd.Env, Cwd: cmd.Dir}
	if cmd.SysProcAttr != nil {
		child.CommandLine = cmd.SysProcAttr.CmdLine
	}
	return child
}
func applyCommandLine(cmd *exec.Cmd, line string) { cmd.SysProcAttr.CmdLine = line }
