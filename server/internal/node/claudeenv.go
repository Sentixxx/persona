package node

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
)

// paneEnvOfPID reads the engine pane variables (enginePaneEnvs) from a process's environment: what tells a claude in
// a terminal of Persona's engines from one in a terminal of the user's own. Per platform (claudeenv_*.go); nil where
// it cannot be read, and then every cli claude counts as outside (a claude whose engine lists it is in seen already,
// so the cost is only a claude in a pane its engine has not reported). Cached per pid and start: a pid's environment
// does not change, and the list is rebuilt every second.
var paneEnvOfPID func(pid int) map[string]string = cachedPaneEnv

var paneEnvCache = struct {
	sync.Mutex
	m map[int]paneEnvEntry
}{m: map[int]paneEnvEntry{}}

type paneEnvEntry struct {
	start string // procStartMark when read ("" where the system does not tell)
	env   map[string]string
	at    time.Time
}

// paneEnvKeep: how long an entry is used without looking at the process again where no start time tells a reused pid
// apart (macOS, Windows): long enough for the list's every-second rebuild, short enough for a pid Windows reuses.
const paneEnvKeep = 30 * time.Second

func cachedPaneEnv(pid int) map[string]string {
	start := procStartMark(pid)
	paneEnvCache.Lock()
	e, ok := paneEnvCache.m[pid]
	paneEnvCache.Unlock()
	if ok && e.start == start && (start != "" || time.Since(e.at) < paneEnvKeep) {
		return e.env
	}
	env := readPaneEnv(pid)
	paneEnvCache.Lock()
	if len(paneEnvCache.m) > 512 {
		paneEnvCache.m = map[int]paneEnvEntry{}
	}
	paneEnvCache.m[pid] = paneEnvEntry{start: start, env: env, at: time.Now()}
	paneEnvCache.Unlock()
	return env
}

const agyConversationEnv = "ANTIGRAVITY_CONVERSATION_ID"

var personaSessionEnvNames = func() []string {
	canonical, legacy := compat.EnvNames("PERSONA_SESSION_ID")
	if legacy == "" || legacy == canonical {
		return []string{canonical}
	}
	return []string{canonical, legacy}
}()

// runtimeEnvSessionID returns the Persona session ID carried in a process's environment,
// preferring the canonical PERSONA_SESSION_ID over its compatibility alias.
func runtimeEnvSessionID(env map[string]string) string {
	for _, name := range personaSessionEnvNames {
		if id := env[name]; id != "" {
			return id
		}
	}
	return ""
}

// pickedEnv takes the pane variables (paneEnvKeys: the engines', and tmux's) out of an environment listing (NAME=value,
// NUL- or space-separated: /proc/<pid>/environ, ps -E).
var observedClaudeEnvKeys = append(append(append([]string(nil), paneEnvKeys...),
	"CLAUDE_CODE_MAX_CONTEXT_TOKENS", "CLAUDE_CODE_AUTO_COMPACT_WINDOW", agyConversationEnv,
	"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION", "CODEX_THREAD_ID", "PERSONA_AGENT_INTRODUCED"),
	personaSessionEnvNames...)

var observedClaudeEnvSet = func() map[string]bool {
	m := make(map[string]bool, len(observedClaudeEnvKeys))
	for _, k := range observedClaudeEnvKeys {
		m[k] = true
	}
	return m
}()

var agentEnvMarkers = [...]struct {
	key, own string
	truthy   bool
}{
	{"PERSONA_AGENT_INTRODUCED", "", true}, {"CLAUDE_CODE_CHILD_SESSION", "", true}, {"CLAUDECODE", "claude", true},
	{"CLAUDE_CODE_SESSION_ID", "claude", false}, {"CODEX_THREAD_ID", "codex", false}, {agyConversationEnv, agyAgent, false},
}

func agentIntroducedByEnv(env map[string]string, agent, ownID string) bool {
	for _, m := range agentEnvMarkers {
		if v := strings.TrimSpace(env[m.key]); v != "" {
			if m.truthy {
				if lv := strings.ToLower(v); m.own != agent && lv != "0" && lv != "false" && lv != "no" {
					return true
				}
			} else if m.own != agent || v != ownID {
				return true
			}
		}
	}
	return false
}

func isEnvSep(c byte) bool { return c == 0 || c == ' ' || (c >= '\t' && c <= '\r') }

// pickedEnv scans NUL- or whitespace-separated NAME=VALUE listings in one zero-regex pass.
func pickedEnv(listing string) map[string]string {
	out := map[string]string{}
	for i, n := 0, len(listing); i < n; {
		for i < n && isEnvSep(listing[i]) {
			i++
		}
		start := i
		for i < n && !isEnvSep(listing[i]) {
			i++
		}
		if eq := strings.IndexByte(listing[start:i], '='); eq > 0 && start+eq+1 < i {
			if k := listing[start : start+eq]; observedClaudeEnvSet[k] && out[k] == "" {
				out[k] = listing[start+eq+1 : i]
			}
		}
	}
	return out
}

// attachImages appends the saved pictures' paths to text in the tag the apps show as thumbnails.
func attachImages(text string, paths []string) string {
	if len(paths) == 0 {
		return text
	}
	return strings.TrimSpace(text) + "\n\n<attached_images>\n" + strings.Join(paths, "\n") + "\n</attached_images>"
}
