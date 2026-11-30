# Profiling a Persona process

Who this is for: maintainers and Agents finding out where a hub, manager or node spends its CPU. Nobody using Persona
needs it, and nothing in the apps turns it on.

The hub (`personad hub`), the manager (`personad assistant`, `persona-manager`), the node (`personad node`,
`persona-node node`) and the other `personad` commands can record a Go CPU profile of themselves on request
(`server/internal/selfprofile`, #19140). It is **off** by default and can only be turned on from the machine the process
runs on: by an environment variable when the process starts, and then a file in the directory it names. Nothing listens
on a port.

The split-out `persona-hub` program has no switch: the packages it may link are a fixed list (`internal/depguard`), and
this one is not on it. A hub run as `personad hub`, as the hub machine runs it, has the switch, and so does the manager
in either form.

## Turning it on

Set `PERSONA_PROFILE_DIR` to an absolute directory in the process's environment and start (or restart) the process. A
process started without it never looks at anything. With it, the process looks in that directory every 5 seconds for a
file named `start`, and logs one line saying so (`selfprofile: put a file named "start" in …`).

Restarting the hub, the manager or a node interrupts what runs there: do it when that is acceptable.

- **A Mac's resident node** (launchd `com.persona.node`, `docs/operations/link.md`):
  `launchctl setenv PERSONA_PROFILE_DIR /tmp/persona-profiles`, then `launchctl kickstart -k gui/$(id -u)/com.persona.node`.
- **The hub machine** (systemd user unit `personad`; the manager and a node the hub starts there inherit its
  environment): `systemctl --user set-environment PERSONA_PROFILE_DIR=/tmp/persona-profiles`, then
  `systemctl --user restart personad`.
- **A node the hub starts over ssh** (`personad node --stdio`): it has the environment of the ssh command on that
  computer, so export the variable in the file the remote shell reads for commands (`~/.zshenv` for zsh; `~/.bashrc` for
  bash on most systems). It takes effect the next time the hub starts that node.
- **A process you start yourself**: `PERSONA_PROFILE_DIR=/tmp/persona-profiles personad …`.

Create the directory first (`mkdir -m 700 /tmp/persona-profiles`). One directory can serve several processes: each
names its files after itself.

## Recording

1. `touch /tmp/persona-profiles/start`: within 5 seconds every process watching the directory starts recording.
2. Let it run through what you want to see (a few minutes of the idle load, a busy period).
3. `rm /tmp/persona-profiles/start`: within 5 seconds each one stops and writes, next to it,
   `<role>-<pid>-<UTC time>.cpu.pprof`, `.heap.pprof` and `.goroutines.txt`. The role is the command (`hub`,
   `assistant`, `node`, `mcp`; `manager` for `persona-manager`).

A recording stops by itself after 10 minutes, even with `start` still there. A `start` left in place records once: to
record again, `touch` it again (a newer modification time) or remove it and create it anew.

Read the CPU profile with Go's tools on any computer (the file carries its function names):
`go tool pprof -top -nodecount=40 <file>.cpu.pprof`, or `go tool pprof -http=127.0.0.1:0 <file>.cpu.pprof` for the
graph in a local browser. Unlike `sample` on macOS, which loses the Go caller of every system call in a stripped
binary, the profile attributes time in system calls (`stat`, `fork`, reading pipes) to the Go code that made them.

## Turning it off

- Stop a recording: remove `start`.
- Stop the watching: remove the variable and restart the process (`launchctl unsetenv PERSONA_PROFILE_DIR` and the same
  `kickstart -k`; `systemctl --user unset-environment PERSONA_PROFILE_DIR` and `restart personad`; take it out of
  `~/.zshenv` / `~/.bashrc` for an ssh-started node).
- Delete the profiles when done (`rm -r /tmp/persona-profiles`).

## Cost and what the files hold

Off, it costs nothing: no goroutine runs. Watching costs one `stat` every 5 seconds. Recording costs what Go's CPU
profiler costs (100 samples a second, a few percent of the profiled work).

The files hold function names, source file paths of the build, call stacks and counts (CPU samples, allocated and live
memory per call site); `.goroutines.txt` lists stacks without argument values. They hold no messages, tokens or other
data the process handles. They are written readable by your user alone (0600); keep them on the machine or share them
only with maintainers.
