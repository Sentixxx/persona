package node

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// The agy CLI reads its account once when a process starts, keeps it in memory and writes that account's token back at
// every hourly refresh, so a sign-in made after the warm model.run worker started never reaches it (#10368, #17860).
// The worker's key stamps where the CLI keeps its sign-in: antigravity-oauth-token on Linux (agyWarmKey.oauthStat) and,
// on macOS, the login-keychain item. Only the item's attributes are read: `security find-generic-password` without -g
// or -w prints no secret.

const (
	agyKeychainProgram = "/usr/bin/security"
	agyKeychainService = "gemini"
	agyKeychainAccount = "antigravity"
	agyKeychainMissing = 44 // `security` exits 44 when the item does not exist
	agyKeychainWait    = 5 * time.Second
)

// agyFileSignInEnv is the agy setting that keeps its sign-in in the token file of its data directory, never the OS
// keyring.
const agyFileSignInEnv = "AGY_CLI_FORCE_FILE_TOKEN_STORAGE"

// agyKeepsFileSignIn reports whether an agy using dataDir must stay on its token file (#19904). agy keeps its sign-in
// in the OS keyring, or in antigravity-oauth-token where it can't use the keyring (an SSH session, say). After saving a
// token to the keyring it deletes that file as a leftover copy, so an agy the node starts from the login session would
// sign out every agy that uses the file. A value env already sets wins.
func agyKeepsFileSignIn(env []string, dataDir string) bool {
	if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, agyFileSignInEnv+"=") }) {
		return false
	}
	_, err := os.Stat(filepath.Join(dataDir, "antigravity-oauth-token"))
	return err == nil
}

// agyFileSignInAssignment is the shell assignment that keeps an agy a script starts on dataDir's token file, or ""
// without the file. A value the environment or the shell's startup files set wins.
func agyFileSignInAssignment(dataDir string) string {
	if !agyKeepsFileSignIn(nil, dataDir) {
		return ""
	}
	return agyFileSignInEnv + `="${` + agyFileSignInEnv + `-1}"`
}

// withAgyFileSignIn is env with agyFileSignInEnv set when agyKeepsFileSignIn says so.
func withAgyFileSignIn(env []string, dataDir string) []string {
	if !agyKeepsFileSignIn(env, dataDir) {
		return env
	}
	return append(slices.Clip(env), agyFileSignInEnv+"=1")
}

// agyKeychainStampFn is replaced in tests.
var agyKeychainStampFn = agyKeychainStamp

var agyKeychainLast struct {
	sync.Mutex
	stamp string
}

var agyKeychainDate = lazyre.New(`^\s*"(cdat|mdat)"<timedate>=.*?"([0-9]{14}Z)`)

// agyKeychainStamp answers the keychain item's dates ("keychain:<created>:<modified>"), "keychain:none" without an
// item, or "" off macOS. A failed read keeps the last answer, so a transient failure never looks like a new sign-in.
func agyKeychainStamp() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), agyKeychainWait)
	defer cancel()
	out, err := exec.CommandContext(ctx, agyKeychainProgram, "find-generic-password", "-s", agyKeychainService, "-a", agyKeychainAccount).Output()
	stamp := ""
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		stamp = parseAgyKeychainStamp(out)
	case errors.As(err, &exitErr) && exitErr.ExitCode() == agyKeychainMissing:
		stamp = "keychain:none"
	}
	agyKeychainLast.Lock()
	defer agyKeychainLast.Unlock()
	if stamp == "" {
		return agyKeychainLast.stamp
	}
	agyKeychainLast.stamp = stamp
	return stamp
}

func parseAgyKeychainStamp(out []byte) string {
	dates := map[string]string{}
	for _, line := range bytes.Split(out, []byte("\n")) {
		if m := agyKeychainDate.FindSubmatch(line); m != nil {
			dates[string(m[1])] = string(m[2])
		}
	}
	if dates["mdat"] == "" {
		return ""
	}
	return "keychain:" + dates["cdat"] + ":" + dates["mdat"]
}

// agyAccountTrouble reports whether a turn's whole answer is agy's quota or sign-in error line (proto.CLIErrorKind):
// the worker that gave it may hold an account the CLI has since left, so it is not kept for the next request.
func agyAccountTrouble(text string) bool {
	kind, _ := proto.CLIErrorKind(text)
	return kind == proto.CLIErrorQuota || kind == proto.CLIErrorSignedOut
}
