package node

// Process-level and PATH-level 1Password CLI (`op`) guard for Persona-started Agent and Assistant sessions.
//
// 1Password Desktop authorizes `op` per process chain: the resident node's `onepassword` extension holds one approval,
// whereas any Agent shell, script (`shutil.which("op")`), or direct absolute-path invocation (`/opt/homebrew/bin/op`)
// is a separate process chain that triggers an interactive desktop approval prompt on macOS/Linux.
//
// Two complementary layers are injected ONLY into Persona-started Agent / Assistant session environments (never into
// the `personad` node process itself, never into `pluginHost` extension processes, and never into user-opened shells):
//
//  1. Environment layer (survives absolute paths, indirect script execution, and PATH reordering by shell rc files):
//     - OP_BIOMETRIC_UNLOCK_ENABLED=false  disables 1Password CLI v2 desktop app IPC / biometric integration.
//     - OP_CONFIG_DIR=<nodeDir>/op-guard/config  points `op` at an empty Persona-managed directory so it neither reads
//       the user's `~/.config/op` state nor triggers desktop app authorization.
//  2. PATH shim layer (catches `op` and `shutil.which("op")` with actionable guidance):
//     - <nodeDir>/op-guard/bin/op is prepended to PATH in Persona-started sessions.
//     - Allows only non-prompting `--version`, `-v`, `version`, and `whoami` (delegating to the real `op` outside the
//       shim directory while keeping the guard environment intact).
//     - Refuses all other calls with bilingual guidance pointing to `personad tool onepassword_vaults`,
//       `personad tool onepassword_search`, `personad tool onepassword_item`, `secret_env`, and
//       `personad tool secret_store --from-file -`.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	opBiometricUnlockEnv = "OP_BIOMETRIC_UNLOCK_ENABLED"
	opConfigDirEnv       = "OP_CONFIG_DIR"
	opGuardBinCarrierEnv = "PERSONA_OP_GUARD_BIN"

	opGuardDirName       = "op-guard"
	opGuardBinDirName    = "bin"
	opGuardConfigDirName = "config"
	opGuardShimMark      = "# Persona 1Password CLI guard (node/op_guard.go)"
)

// opGuardOS controls platform activation (overridden in tests). Disabled only on Windows where POSIX sh shims do not
// apply; active on both macOS (darwin) and Linux.
var opGuardOS = runtime.GOOS

func opGuardActive(nodeDir string) bool {
	return opGuardOS != "windows" && strings.TrimSpace(nodeDir) != "" && filepath.IsAbs(nodeDir)
}

func opGuardBinDir(nodeDir string) string {
	return filepath.Join(nodeDir, opGuardDirName, opGuardBinDirName)
}

func opGuardConfigDir(nodeDir string) string {
	return filepath.Join(nodeDir, opGuardDirName, opGuardConfigDirName)
}

func opGuardShimPath(nodeDir string) string {
	return filepath.Join(opGuardBinDir(nodeDir), "op")
}

// opGuardShimScript is the POSIX /bin/sh shim placed at <nodeDir>/op-guard/bin/op.
// It delegates only non-prompting metadata/version commands (`--version`, `-v`, `version`, `whoami`) to the real `op`
// outside its own directory and refuses every other invocation with clear guidance.
const opGuardShimScript = `#!/bin/sh
` + opGuardShimMark + `
# Blocks direct 1Password CLI calls in Persona-started Agent sessions to prevent desktop approval prompts.
case "${1-}" in
  --version|-v|version|whoami)
    self_dir=$(CDPATH= cd -- "$(dirname -- "$0")" 2>/dev/null && pwd -P)
    real_op=""
    old_ifs=$IFS
    IFS=:
    for d in ${PATH-}; do
      [ -n "$d" ] || continue
      cand_dir=$(CDPATH= cd -- "$d" 2>/dev/null && pwd -P) || continue
      [ "$cand_dir" = "$self_dir" ] && continue
      if [ -x "$d/op" ] && [ ! -d "$d/op" ]; then
        real_op="$d/op"
        break
      fi
    done
    IFS=$old_ifs
    if [ -z "$real_op" ]; then
      for p in /opt/homebrew/bin/op /usr/local/bin/op /usr/bin/op; do
        if [ -x "$p" ] && [ ! -d "$p" ]; then
          real_op="$p"
          break
        fi
      done
    fi
    if [ -z "$real_op" ]; then
      printf '%s\n' "op: command not found" >&2
      exit 127
    fi
    exec "$real_op" "$@"
    ;;
esac
cat >&2 <<'EOF'
Refused: direct 1Password CLI (` + "`op`" + `) calls are disabled in Persona-started Agent sessions to prevent desktop approval prompts (1Password authorizes ` + "`op`" + ` per process chain).
已拒绝：Persona 启动的 Agent 会话禁止直接调用 1Password CLI（` + "`op`" + `），以避免触发桌面端授权弹窗。

Use Persona's non-prompting secret channels instead / 请改用 Persona 的不弹窗密钥通道：
- Read-only metadata (vaults / search / item fields & op:// references, never secret values):
  personad tool onepassword_vaults
  personad tool onepassword_search '{"query":"..."}'
  personad tool onepassword_item '{"vault":"...","item":"..."}'
- Pass a secret value to an Agent run (phone-approved): agent_start with secret_env
- Create or update an item (phone-approved encrypted write): personad tool secret_store --from-file -
EOF
exit 1
`

// ensureOpGuard materializes the isolated OP_CONFIG_DIR and the `op` PATH shim under nodeDir.
// Idempotent: skips writing when the shim already has the exact expected bytes and permissions.
func ensureOpGuard(nodeDir string) error {
	if !opGuardActive(nodeDir) {
		return nil
	}
	cfgDir := opGuardConfigDir(nodeDir)
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return err
	}
	binDir := opGuardBinDir(nodeDir)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return err
	}
	shimPath := opGuardShimPath(nodeDir)
	if cur, err := os.ReadFile(shimPath); err == nil && string(cur) == opGuardShimScript {
		if fi, serr := os.Stat(shimPath); serr == nil && fi.Mode().Perm() == 0o755 {
			return nil
		}
	}
	tmp, err := os.CreateTemp(binDir, ".op-shim-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(opGuardShimScript); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, shimPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// opGuardEnvList returns the process-inherited guard variables (excluding PATH) for nodeDir.
func opGuardEnvList(nodeDir string) []string {
	if !opGuardActive(nodeDir) {
		return nil
	}
	_ = ensureOpGuard(nodeDir)
	return []string{
		opBiometricUnlockEnv + "=false",
		opConfigDirEnv + "=" + opGuardConfigDir(nodeDir),
	}
}

// prependPathList puts dir first in a colon/ListSeparator-delimited PATH without duplicating an existing entry.
func prependPathList(pathVal, dir string) string {
	if dir == "" {
		return pathVal
	}
	sep := string(os.PathListSeparator)
	cleanDir := filepath.Clean(dir)
	var parts []string
	parts = append(parts, dir)
	for _, p := range strings.Split(pathVal, sep) {
		if p == "" {
			continue
		}
		if filepath.Clean(p) == cleanDir {
			continue
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, sep)
}

// withOpGuardEnv returns env with the 1Password CLI guard variables set and the shim directory prepended to PATH.
func withOpGuardEnv(env []string, nodeDir string) []string {
	if !opGuardActive(nodeDir) {
		return env
	}
	_ = ensureOpGuard(nodeDir)
	curPath := envValue(env, "PATH")
	if curPath == "" {
		curPath = os.Getenv("PATH")
	}
	out := withoutEnv(env, []string{opBiometricUnlockEnv, opConfigDirEnv, "PATH"})
	out = append(out,
		opBiometricUnlockEnv+"=false",
		opConfigDirEnv+"="+opGuardConfigDir(nodeDir),
		"PATH="+prependPathList(curPath, opGuardBinDir(nodeDir)),
	)
	return out
}

// opGuardCommandPrefix returns inline shell assignments for agentCommand (agentenv.go).
// POSIX sh/bash/zsh receive OP_BIOMETRIC_UNLOCK_ENABLED=false, OP_CONFIG_DIR=<cfg>, and PATH=<bin>:"$PATH"
// (double-quoted $PATH without apostrophes so herdr's resume_argv dquote check also accepts it).
// fish receives OP_BIOMETRIC_UNLOCK_ENABLED=false and OP_CONFIG_DIR=<cfg> (fish PATH is a list, not a colon string).
func opGuardCommandPrefix(nodeDir string, q func(string) string, fish bool) string {
	if !opGuardActive(nodeDir) {
		return ""
	}
	_ = ensureOpGuard(nodeDir)
	prefix := opBiometricUnlockEnv + "=false " + opConfigDirEnv + "=" + q(opGuardConfigDir(nodeDir)) + " "
	if !fish {
		prefix += "PATH=" + q(opGuardBinDir(nodeDir)) + `:"$PATH" `
	}
	return prefix
}

// opGuardShellRestorePathSnippet ensures the op-guard shim directory stays at the front of PATH even after an
// interactive shell rc file (e.g. ~/.zshrc or /etc/profile via macOS path_helper) reorders PATH.
const opGuardShellRestorePathSnippet = `
if [ -n "${` + opGuardBinCarrierEnv + `-}" ]; then
  case ":${PATH-}:" in
    *:"${` + opGuardBinCarrierEnv + `}":*) ;;
    *) PATH="${` + opGuardBinCarrierEnv + `}${PATH:+:$PATH}" ;;
  esac
  case "${PATH-}" in
    "${` + opGuardBinCarrierEnv + `}"|"${` + opGuardBinCarrierEnv + `}":*) ;;
    *) PATH="${` + opGuardBinCarrierEnv + `}${PATH:+:$PATH}" ;;
  esac
  builtin export PATH || exit
  builtin unset ` + opGuardBinCarrierEnv + ` || exit
fi
`
