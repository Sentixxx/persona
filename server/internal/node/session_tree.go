package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

type treeWriterKey struct{}

func treeChildID(ctx context.Context) string {
	id, _ := ctx.Value(treeSessionKey{}).(string)
	return id
}

type treeWriterWorkspace struct {
	Path      string
	Engine    string
	Sandboxed bool
}

func treeWriterFrom(ctx context.Context) treeWriterWorkspace {
	v, _ := ctx.Value(treeWriterKey{}).(treeWriterWorkspace)
	return v
}

func treeWriterRefusal(ctx context.Context) error {
	const code = "tree_writer_unsupported"
	return refusal(code, i18n.T(i18n.From(ctx), "rpc-errors."+code), nil)
}

// A separate method prevents older nodes from ignoring the writer restriction.
func (n *Node) treeWriterStart(ctx context.Context, raw json.RawMessage) (any, error) {
	ctx = promptLanguageContext(ctx, raw)
	ctx = i18n.With(ctx, i18n.Lang(agentPromptLanguage(ctx)).Or(i18n.From(ctx)))
	var p struct {
		Cwd    string `json:"cwd"`
		Engine string `json:"worktree_engine"`
		OpID   string `json:"op_id"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cwd == "" || !strings.HasPrefix(p.OpID, "tree-writer-") {
		return nil, treeWriterRefusal(ctx)
	}
	ctx = context.WithValue(ctx, treeWriterKey{}, treeWriterWorkspace{Path: p.Cwd, Engine: p.Engine})
	return n.handleMethod(ctx, "session.start", raw)
}

func (n *Node) verifyTreeWriterStart(ctx context.Context, worktree treeWriterWorkspace, cwd string) error {
	status, err := n.worktreeStatus(ctx, worktree.Engine, worktree.Path)
	if err != nil || !status.Ours || !status.Worktree || status.Path == "" || status.Root == "" ||
		realPath(status.Path) == realPath(status.Root) || realPath(status.Path) != realPath(cwd) {
		return treeWriterRefusal(ctx)
	}
	return nil
}

func (n *Node) treeWriterArgs(ctx context.Context, cwd, launcher string, argv []string) []string {
	if (runtime.GOOS == "linux" || runtime.GOOS == "darwin") && len(argv) != 0 {
		env := append(withoutEnv(os.Environ(), []string{"CODEX_HOME"}), "CODEX_HOME="+n.codexHome())
		if bounded, err := treeWriterCodexArgs(ctx, argv); err == nil && verifyTreeCodexConfig(ctx, env, cwd, n.home) == nil {
			return bounded
		}
	}
	n.logf("session tree writer on launcher %q: worktree boundary is advisory", launcher)
	return argv
}

func treeWriterSandboxed(argv []string) bool {
	for i := 1; i < len(argv); i++ {
		if argv[i] == "sandbox_workspace_write.writable_roots=[]" && argv[i-1] == "-c" {
			return true
		}
	}
	return false
}

// Only a direct Codex launcher can take this policy. Options that could add
// directories, redirect execution, load a profile or bypass the sandbox fail
// before the node creates a terminal.
func treeWriterCodexArgs(ctx context.Context, argv []string) ([]string, error) {
	if len(argv) == 0 || filepath.Base(argv[0]) != "codex" {
		return nil, treeWriterRefusal(ctx)
	}
	for i := 1; i < len(argv); i++ {
		flag, value, inline := strings.Cut(argv[i], "=")
		switch flag {
		case "--no-alt-screen":
			if inline {
				return nil, treeWriterRefusal(ctx)
			}
		case "--model", "-m":
			if !inline {
				i++
				if i == len(argv) {
					return nil, treeWriterRefusal(ctx)
				}
				value = argv[i]
			}
			if value == "" || strings.HasPrefix(value, "-") {
				return nil, treeWriterRefusal(ctx)
			}
		default:
			return nil, treeWriterRefusal(ctx)
		}
	}
	path, err := exec.LookPath("codex")
	if err != nil || !filepath.IsAbs(path) {
		return nil, treeWriterRefusal(ctx)
	}
	if argv[0] != "codex" && (!filepath.IsAbs(argv[0]) || realPath(argv[0]) != realPath(path)) {
		return nil, treeWriterRefusal(ctx)
	}
	// A config override keeps this invocation off Codex's shared daemon.
	return append(append([]string{path}, argv[1:]...), "--sandbox", "workspace-write", "--ask-for-approval", "never",
		"-c", "sandbox_workspace_write.writable_roots=[]",
		"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true",
		"-c", "sandbox_workspace_write.exclude_slash_tmp=true",
		"-c", "sandbox_workspace_write.network_access=false"), nil
}

// Codex's sandbox constrains its tools. Host-side hooks and MCP servers run
// outside that sandbox, so refuse configurations that could enable them.
func verifyTreeCodexConfig(ctx context.Context, env []string, cwd, home string) error {
	paths := append(codexGuardConfigPaths(env, cwd, home), "/etc/codex/config.toml", "/etc/codex/managed_config.toml")
	for _, path := range paths {
		dir := filepath.Dir(path)
		if _, err := os.Lstat(filepath.Join(dir, "hooks.json")); !errors.Is(err, os.ErrNotExist) {
			return treeWriterRefusal(ctx)
		}
		rules, err := os.ReadDir(filepath.Join(dir, "rules"))
		if len(rules) != 0 || err != nil && !errors.Is(err, os.ErrNotExist) {
			return treeWriterRefusal(ctx)
		}
		body, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var config map[string]any
		if err != nil || toml.Unmarshal(body, &config) != nil {
			return treeWriterRefusal(ctx)
		}
		for _, key := range []string{"mcp_servers", "hooks", "default_permissions", "permissions", "profiles", "plugins"} {
			if _, exists := config[key]; exists {
				return treeWriterRefusal(ctx)
			}
		}
		for _, key := range []string{"codex_hooks", "hooks", "apps", "plugins"} {
			if features, ok := config["features"].(map[string]any); ok && features[key] == true {
				return treeWriterRefusal(ctx)
			}
		}
	}
	return nil
}

// The start receipt is carried by the node's normal durable session state.
func treeWriterOf(st sessionState) treeWriterWorkspace {
	if st.TreeWriter.Path == "" && strings.HasPrefix(st.StartOpID, "tree-writer-") {
		return treeWriterWorkspace{Path: st.Cwd}
	}
	return st.TreeWriter
}

func (n *Node) treeSessionID(id string) string {
	if attached := n.codexAttachedThread(id); attached != "" {
		id = attached
	} else if isCodexWaitID(id) && n.state != nil {
		if st, ok := n.state.get(id); ok && strings.HasPrefix(st.StartOpID, "tree-") {
			if thread, _, found := n.state.byStartOp(st.StartOpID); found {
				id = thread
			}
		}
	}
	return n.resolveSessionAlias("session.stop", id)
}

func (n *Node) treeProcess(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	id := n.treeSessionID(p.SessionID)
	known, live, err := n.treeProcessState(ctx, id)
	if err != nil {
		return nil, err
	}
	if !known {
		return nil, refusal(notRetirable, "could not verify session process", nil)
	}
	return map[string]bool{"live": live}, nil
}

func (n *Node) treeProcessState(ctx context.Context, id string) (known, live bool, err error) {
	unlock := n.recovery.lock(id)
	defer unlock()
	return n.treeProcessStateLocked(ctx, id)
}

func (n *Node) treeProcessStateLocked(ctx context.Context, id string) (known, live bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, false, err
	}
	if h, _, owned := n.runtimes.belongs(id); owned {
		if h == nil {
			return false, false, nil
		}
		row, ok := h.row(id)
		return ok && row.Status != proto.StatusUnknown, ok && row.Status != proto.StatusOffline, nil
	}
	if err := n.refreshHostInventory(ctx, true); err != nil {
		return false, false, err
	}
	if _, ok := n.agent(id); ok {
		return true, true, nil
	}
	if path := n.codexPath(id); path != "" && n.codices != nil && n.codexHeldNow(path) {
		return false, false, nil
	}
	if n.restarting(id) || n.uncertainResumes.settling(id, time.Now()) ||
		n.pendingTreeStart(id) || n.openElsewhereRefusal(id) != nil {
		return false, false, nil
	}
	return true, false, nil
}

func (n *Node) pendingTreeStart(id string) bool {
	r := n.starts.get(id)
	return r != nil && r.ended.IsZero()
}

func (n *Node) treeStop(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID     string `json:"session_id"`
		HandoverFence string `json:"tree_handover_fence"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	id := n.treeSessionID(p.SessionID)
	unlock := n.recovery.lock(id)
	defer unlock()
	known, live, err := n.treeProcessStateLocked(ctx, id)
	if err != nil {
		return nil, err
	}
	if !known {
		return nil, refusal(notRetirable, "could not verify session process", nil)
	}
	// Host-native input can arrive after a screen read. Current hosts have no
	// atomic idle-and-stop operation, so a live terminal must be left alone.
	if live {
		return nil, refusal(notRetirable, i18n.T(i18n.From(ctx), "rpc-errors.tree_stop_live_terminal"), nil)
	}
	if err := n.saveTreeHandoverFence(ctx, id, p.HandoverFence); err != nil {
		return nil, err
	}
	return map[string]bool{"stopped": false}, nil
}

func treeStopScreenIdle(agent, shown string) bool {
	switch agent {
	case "codex":
		view := screen.ReadCodex(shown)
		return view.View == screen.CodexComposer && view.Draft == "" && !view.Working && len(view.Queued) == 0
	case "claude":
		code, input := screen.CheckClaude(shown)
		return code == "" && input.Box && !input.Draft
	default:
		return false
	}
}

type treeIdleSendKey struct{}

func treeIdleOnly(ctx context.Context) bool {
	idle, _ := ctx.Value(treeIdleSendKey{}).(bool)
	return idle
}

func treePromptBusy(ctx context.Context) error {
	return refusal("agent_busy", i18n.T(i18n.From(ctx), "rpc-errors.tree_prompt_busy"), nil)
}

func (n *Node) treeIdleSend(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	id := n.treeSessionID(p.SessionID)
	if n.isAssistantSession(id) || n.runtimeAssistant(id) {
		return nil, treePromptBusy(ctx)
	}
	if _, _, owned := n.runtimes.belongs(id); owned {
		return nil, treePromptBusy(ctx)
	}
	if !n.a2aIdleSession(ctx, id, false, true) {
		return nil, treePromptBusy(ctx)
	}
	if a, live := n.agent(id); live && a.Agent != "claude" && a.Agent != "codex" {
		return nil, treePromptBusy(ctx)
	}
	return n.handleMethod(context.WithValue(ctx, treeIdleSendKey{}, true), "session.send", withSessionID(raw, id))
}

// The recovery lock orders the durable handover fence against ordinary Resume.
func (n *Node) saveTreeHandoverFence(ctx context.Context, id, token string) error {
	if token == "" {
		return nil
	}
	state, exists := n.state.get(id)
	if state.TreeHandoverFence != "" && state.TreeHandoverFence != token {
		current, currentErr := time.Parse(time.RFC3339Nano, state.TreeHandoverFence)
		next, nextErr := time.Parse(time.RFC3339Nano, token)
		if currentErr != nil || nextErr != nil || !next.After(current) {
			return refusal(notRetirable, i18n.T(i18n.From(ctx), "rpc-errors.tree_handover_pending"), nil)
		}
	}
	if exists {
		n.state.update(id, func(st *sessionState) bool {
			st.TreeHandoverFence = token
			return true
		})
	} else {
		state.TreeHandoverFence = token
		n.state.put(id, state)
	}
	if n.peer != nil {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var saved struct {
			Sessions map[string]sessionState `json:"sessions"`
		}
		if err := n.peer.Call(cctx, "state.load", map[string]any{}, &saved); err != nil || saved.Sessions[id].TreeHandoverFence != token {
			return errors.New("the handover fence could not be confirmed")
		}
	}
	return nil
}

func (n *Node) checkTreeResumeFence(ctx context.Context, id, release string) error {
	if err := n.state.loaded(ctx); err != nil {
		return err
	}
	state, _ := n.state.get(id)
	if state.TreeHandoverFence == "" {
		return nil
	}
	if state.TreeHandoverFence != release {
		return refusal(notRetirable, i18n.T(i18n.From(ctx), "rpc-errors.tree_handover_pending"), nil)
	}
	n.state.update(id, func(st *sessionState) bool {
		st.TreeHandoverFence = ""
		return true
	})
	return nil
}

func (n *Node) saveLegacyTreeWriter(ctx context.Context, id, cwd, launcher string, writer treeWriterWorkspace) error {
	state, _ := n.state.get(id)
	if state.TreeWriter.Path == "" {
		state.TreeWriter = writer
		state.Cwd, state.Launcher = cwd, launcher
		n.state.put(id, state)
	}
	if n.peer == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var saved struct {
		Sessions map[string]sessionState `json:"sessions"`
	}
	if err := n.peer.Call(cctx, "state.load", map[string]any{}, &saved); err != nil || saved.Sessions[id].TreeWriter.Path != writer.Path {
		return treeWriterRefusal(ctx)
	}
	return nil
}
