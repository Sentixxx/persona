package node

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/quota"
)

// launcherHTTP is how a quota plugin on the hub reads a ~/.zshrc launcher's quota (docs/extensions/extensions.md "Quota"): the probe
// gives the gateway and the key the launcher sets; this machine sends the plugin's request to that gateway only (the
// address is the one this machine reaches it by) with the key put in for ${launcher_key}, and answers with the key
// taken out. The key never leaves the machine and the plugin never sees it. Without a request: the gateway's address,
// for the plugin to know which gateway it is asked about.
func (n *Node) launcherHTTP(ctx context.Context, name string, req *quota.Request) (any, error) {
	p, err := n.launcherProbe(ctx, name)
	if err != nil {
		return nil, err
	}
	return launcherQuotaAnswer(ctx, p, req, quota.Do, func(ctx context.Context, p Probe) (string, error) { return runKeyHelper(ctx, p, n.home) })
}

type launcherQuotaDo func(ctx context.Context, client *http.Client, base, key string, req quota.Request) (quota.Response, error)

// launcherQuotaAnswer is the decision after a successful probe, split out so the gateway call and the key helper can be
// faked in tests. The key is the environment's, else (a claude launcher whose --settings has an apiKeyHelper, #29714)
// what the helper prints, run only when a request is sent and used for that request alone: never stored, logged or put
// in an error. The metadata answer says there is a key when there is a helper, without running it.
func launcherQuotaAnswer(ctx context.Context, p Probe, req *quota.Request, do launcherQuotaDo, helper keyHelperRun) (any, error) {
	base := firstNonEmpty(p.Env["ANTHROPIC_BASE_URL"], p.Env["OPENAI_BASE_URL"])
	key := firstNonEmpty(p.Env["ANTHROPIC_AUTH_TOKEN"], p.Env["ANTHROPIC_API_KEY"], p.Env["OPENAI_API_KEY"])
	if base == "" {
		return nil, errors.New("这个启动器没有设网关地址（用的是默认的官方接口）")
	}
	if req == nil {
		root, err := quota.Root(base)
		if err != nil {
			return nil, err
		}
		return map[string]any{"base_url": root.String(), "has_key": key != "" || p.keyHelper != ""}, nil
	}
	if key == "" && p.keyHelper != "" && helper != nil {
		if _, err := quota.Target(base, req.URL); err != nil {
			return nil, err
		}
		resolved, err := helper(ctx, p)
		if err != nil {
			return nil, err
		}
		key = resolved
	}
	if key == "" {
		return nil, errors.New("这个启动器没有 Key")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return do(ctx, &http.Client{Timeout: 25 * time.Second}, base, key, *req)
}

// keyHelperRun runs a launcher's apiKeyHelper and gives the key it prints (runKeyHelper; a test substitutes a fake).
type keyHelperRun func(ctx context.Context, p Probe) (string, error)

// launcherKeyHelperTimeout is how long an apiKeyHelper may take to print a key (a password manager's command line can
// ask the network first); a test shortens it.
var launcherKeyHelperTimeout = 15 * time.Second

var (
	errLauncherKeyHelper        = i18n.Err("node-launcherquota.key_helper_failed")
	errLauncherKeyHelperTimeout = i18n.Err("node-launcherquota.key_helper_timeout")
)

// runKeyHelper runs p's apiKeyHelper as Claude Code does: a shell command (/bin/sh -c; cmd /C on Windows) in the
// environment the launcher gave the agent (the probe's, over this process's), from home, its trimmed output the key.
// Nothing of it is kept: no stderr is read, and a failure (a non-zero exit, no output, more than one line, the
// timeout) says only that the helper gave no key, never the command or what it printed.
func runKeyHelper(ctx context.Context, p Probe, home string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, launcherKeyHelperTimeout)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", p.keyHelper)
	} else {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", p.keyHelper)
	}
	env := withoutEnv(os.Environ(), p.Unset)
	for k, v := range p.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env, cmd.Dir, cmd.Stdin, cmd.Stderr = env, home, nil, io.Discard
	killGroupOnCancel(cmd)
	out := &cappedBuffer{max: 64 << 10}
	cmd.Stdout = out
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", errLauncherKeyHelperTimeout
	}
	key := strings.TrimSpace(string(out.buf))
	if err != nil || out.dropped > 0 || key == "" || strings.ContainsAny(key, "\r\n\x00") {
		return "", errLauncherKeyHelper
	}
	return key, nil
}
