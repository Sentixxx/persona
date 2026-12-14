package node

// The 1Password CLI inside the sessions Persona starts (#17679, the follow-up of the 1Password extension's quiet asks).
// 1Password authorizes `op` per process chain: the resident node and its extension hold one approval, and any Agent,
// terminal or script that starts `op` itself is another chain, so a Mac without Touch ID leaves an approval dialog
// nobody can answer until it expires. An Agent Persona starts may run `op` in Bash; the sessions Persona starts load
// the PreToolUse hooks (doctor.go hookSettingsForOS), and this decides those commands here, at once, with no card. The
// calls that never prompt (`op --version`, `op whoami`) pass, and so does everything when a service-account token is
// set; the rest is refused with the node and extension tools that keep the secret out of the model's context. What a
// script does once it runs, the sessions the user starts themselves (their global hooks only report, globalhooks.go),
// and any other program that starts `op` are not covered; docs/extensions/secret-providers.md says so.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// opGateOS is the system the gate runs on (tests set it): the per-process approval is the Mac App's, so elsewhere the
// CLI has no such prompt and nothing is refused.
var opGateOS = runtime.GOOS

// opServiceAccountEnv is 1Password's service-account token: it authorizes without the desktop app, so a command that
// carries it never opens a prompt. Persona does not use one, but an owner who does is not blocked.
const opServiceAccountEnv = "OP_SERVICE_ACCOUNT_TOKEN"

// opWrappers run the program named after them (with options of their own first, which are skipped).
var opWrappers = map[string]bool{
	"env": true, "sudo": true, "exec": true, "nohup": true, "time": true, "command": true, "nice": true,
	"timeout": true, "stdbuf": true,
}

// opShellControls are shell keywords that can precede a command in a segment shellcmd.Split keeps whole.
var opShellControls = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "while": true, "until": true, "do": true,
	"!": true, "{": true, "}": true,
}

// shellWordsMention finds a gate word after the shell removes quotes and escapes: `o'p'` runs `op`.
func shellWordsMention(command, word string) bool {
	cleaned := strings.NewReplacer("'", "", "\"", "", "\\", "").Replace(command)
	for _, token := range strings.FieldsFunc(cleaned, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || strings.ContainsRune(";&|(){}<>", r)
	}) {
		if token == word || filepath.Base(token) == word {
			return true
		}
	}
	return false
}

func shellQuotesBalanced(command string) bool {
	var single, double bool
	escaped := false
	for _, r := range command {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		switch {
		case r == '\'' && !double:
			single = !single
		case r == '"' && !single:
			double = !double
		}
	}
	return !single && !double
}

// opWrapperValues: the wrapper options that take the next word, by wrapper. An option not listed for that wrapper is
// skipped alone (the safest reading of the command follows it), and an --option=value carries its value already.
var opWrapperValues = map[string]map[string]bool{
	"env": {
		"-u": true, "--unset": true, "-C": true, "--chdir": true, "-S": true, "--split-string": true,
	},
	"sudo": {
		"-g": true, "--group": true, "-p": true, "--prompt": true, "-h": true, "--host": true,
		"-u": true, "--user": true, "-r": true, "--role": true, "-t": true, "--type": true,
		"-U": true, "--other-user": true, "-D": true, "-R": true, "--chroot": true,
		"-C": true, "--close-from": true, "-T": true, "--command-timeout": true,
	},
	"exec":    {"-a": true, "--argv0": true},
	"nice":    {"-n": true, "--adjustment": true},
	"timeout": {"-s": true, "--signal": true, "-k": true, "--kill-after": true},
	"stdbuf":  {"-i": true, "-o": true, "-e": true, "--input": true, "--output": true, "--error": true},
	"time":    {"-f": true, "--format": true, "-o": true, "--output": true},
}

// opCallText looks like an op command somewhere in a command that shellcmd cannot follow: only then is it refused
// without being read.
var opCallText = lazyre.New(`(?:^|[\s;&|(){}])(?:[^\s;&|(){}]*/)?(?:\$?'op'|\$?"op"|op)(?:[\s;&|(){}]|$)`)

// opCall is one `op …` a Bash command runs; serviceAccount is set when its segment carries OP_SERVICE_ACCOUNT_TOKEN.
type opCall struct {
	words          []string
	serviceAccount bool
}

// opCalls is the `op …` commands a Bash command runs: op as the program of a simple command (after variable assignments
// and wrappers such as env, sudo or timeout), inside sh / bash / zsh -c, or in a command substitution. A mention of op
// as an argument (grep, a commit message) is none. ok is false when a command that looks like an op call cannot be
// followed (a heredoc, a subshell, unbalanced quotes): the gate then refuses rather than guess. This is a best effort:
// a script can start op in ways a command line does not show.
func opCalls(cmd string) (calls []opCall, ok bool) {
	return opCallsDepth(cmd, false, 0)
}

func opCallsDepth(cmd string, serviceAccount bool, depth int) (calls []opCall, ok bool) {
	segs, ok := shellcmd.Split(cmd)
	if !ok {
		if opCallText.MatchString(cmd) || shellQuotesBalanced(cmd) && shellWordsMention(cmd, "op") {
			return nil, false
		}
		return nil, true
	}
	for _, s := range segs {
		segmentServiceAccount := serviceAccount
		if depth > 2 {
			for _, nested := range s.Nested {
				if opCallText.MatchString(nested) {
					return nil, false
				}
			}
		} else {
			for _, nested := range s.Nested {
				inner, ok := opCallsDepth(nested, serviceAccount, depth+1)
				if !ok {
					return nil, false
				}
				calls = append(calls, inner...)
			}
		}
		words := s.Words
		for len(words) > 0 && opShellControls[words[0]] {
			words = words[1:]
		}
		commandLookup := false
		for {
			for len(words) > 0 && isAssignment(words[0]) {
				if k, v, _ := strings.Cut(words[0], "="); k == opServiceAccountEnv && v != "" {
					segmentServiceAccount = true
				}
				words = words[1:]
			}
			if len(words) == 0 || !opWrappers[filepath.Base(words[0])] {
				break
			}
			name := filepath.Base(words[0])
			words = words[1:]
			if name == "command" {
				lookup, allValid := false, true
				for len(words) > 0 && strings.HasPrefix(words[0], "-") && words[0] != "-" {
					w := words[0]
					words = words[1:]
					if w == "--" {
						break
					}
					isLookup, valid := isCommandLookupFlag(w)
					if !valid {
						allValid = false
					} else if isLookup {
						lookup = true
					}
				}
				if allValid && lookup {
					commandLookup = true
					break
				}
				continue
			}
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				w := words[0]
				words = words[1:]
				if name == "env" && w == "--split-string" {
					if len(words) == 0 {
						break
					}
					inner, ok := opCallsDepth(words[0], segmentServiceAccount, depth+1)
					if !ok {
						return nil, false
					}
					calls = append(calls, inner...)
					words = words[1:]
					continue
				}
				if name == "env" && strings.HasPrefix(w, "--split-string=") {
					inner, ok := opCallsDepth(strings.TrimPrefix(w, "--split-string="), segmentServiceAccount, depth+1)
					if !ok {
						return nil, false
					}
					calls = append(calls, inner...)
					continue
				}
				if name == "env" && w == "-S" {
					if len(words) == 0 {
						break
					}
					inner, ok := opCallsDepth(words[0], segmentServiceAccount, depth+1)
					if !ok {
						return nil, false
					}
					calls = append(calls, inner...)
					words = words[1:]
					continue
				}
				if strings.Contains(w, "=") {
					continue // --option=value
				}
				if opWrapperValues[name][w] && len(words) > 0 {
					words = words[1:]
				}
			}
			switch name {
			case "timeout":
				if len(words) > 0 {
					words = words[1:] // the duration before the program
				}
			case "env":
				for len(words) > 0 && isAssignment(words[0]) {
					if k, v, _ := strings.Cut(words[0], "="); k == opServiceAccountEnv && v != "" {
						segmentServiceAccount = true
					}
					words = words[1:]
				}
			}
		}
		if len(words) == 0 || commandLookup {
			continue
		}
		switch filepath.Base(words[0]) {
		case "sh", "bash", "zsh":
			for i := 1; i+1 < len(words); i++ {
				if words[i] == "-c" || (strings.HasPrefix(words[i], "-") && strings.HasSuffix(words[i], "c") && !strings.HasPrefix(words[i], "--")) {
					if depth > 2 {
						return nil, !opCallText.MatchString(words[i+1])
					}
					inner, ok := opCallsDepth(words[i+1], segmentServiceAccount, depth+1)
					if !ok {
						return nil, false
					}
					calls = append(calls, inner...)
					break
				}
			}
			continue
		}
		if filepath.Base(words[0]) == "op" {
			calls = append(calls, opCall{words: words, serviceAccount: segmentServiceAccount})
		}
	}
	return calls, true
}

// opGateApplies: the gate is the Mac App's approval, and a service-account token in the hook's own environment
// authorizes without it.
func opGateApplies() bool {
	return opGateOS == "darwin" && os.Getenv(opServiceAccountEnv) == ""
}

// opBashVerdict is why a Bash command running op is refused, "" to let it go.
func opBashVerdict(cmd string) string {
	if !opGateApplies() {
		return ""
	}
	calls, ok := opCalls(cmd)
	if !ok {
		return "Refused: Persona could not follow this command's op call to check it. Use " +
			"`personad tool onepassword_vaults`, `personad tool onepassword_search`, or `personad tool onepassword_item` " +
			"for read-only metadata, `agent_start` with `secret_env` to read a secret, or " +
			"`personad tool secret_store --from-file -` to write one."
	}
	for _, call := range calls {
		if call.serviceAccount || opAllowed(call.words[1:]) {
			continue
		}
		return "Refused: an Agent Persona starts must not run the 1Password CLI directly. 1Password authorizes op per " +
			"process chain, so a call from this Agent's shell asks for an approval nobody may be able to answer. " +
			"Use `personad tool onepassword_vaults`, `personad tool onepassword_search`, or `personad tool onepassword_item` " +
			"to look up a reference, `agent_start` with `secret_env` to read a secret, or " +
			"`personad tool secret_store --from-file -` to write one."
	}
	return ""
}

// opAllowed: the calls that never open an approval. Everything else is refused.
func opAllowed(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "--version", "-v", "version", "whoami":
		return true
	}
	return false
}
