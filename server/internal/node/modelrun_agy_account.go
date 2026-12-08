package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
// The worker's key therefore stamps who the CLI is signed in as: antigravity-oauth-token in its data directory
// (agyTokenFileStamp) and, on macOS, the login-keychain item (agyKeychainStamp).
//
// The stamp is the account, not the write. agy rewrites the stored token at every hourly access-token refresh, which
// changes the file's size and mtime and the keychain item's dates for the same account; a stamp of those replaced the
// worker every hour for nothing (#20670). agySignInIdentity hashes the token's email and refresh token instead, the
// same identity as the Antigravity companion's integrations/antigravity/lib/sign-in.js.

const (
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

// agyKeychainProgram is the macOS keychain tool; tests point it at a fake.
var agyKeychainProgram = "/usr/bin/security"

var agyKeychainDate = lazyre.New(`^\s*"(cdat|mdat)"<timedate>=.*?"([0-9]{14}Z)`)

// agyKeychainCache remembers the item's dates and the identity read for them, so the secret is read only after the
// item was written, about once an hour, not at every model.run.
type agyKeychainCache struct {
	sync.Mutex
	stamp    string // the last answer
	dates    string // the dates the identity was read for
	identity string // "" while the secret could not be read
}

var agyKeychainLast agyKeychainCache

// agyKeychainStamp answers "keychain:<identity>" for the signed-in account, "keychain:none" without an item, or "" off
// macOS. A failed read keeps the last answer, so a transient failure never looks like a new sign-in.
func agyKeychainStamp() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	return agyKeychainLast.read(agyKeychainProgram)
}

func (c *agyKeychainCache) read(program string) string {
	out, missing, ok := runAgyKeychain(program, false)
	dates := ""
	if ok {
		dates = parseAgyKeychainStamp(out)
	}
	c.Lock()
	switch {
	case missing:
		c.stamp, c.dates, c.identity = "keychain:none", "", ""
		c.Unlock()
		return "keychain:none"
	case dates == "":
		defer c.Unlock()
		return c.stamp
	case dates == c.dates && c.identity != "":
		defer c.Unlock()
		return c.stamp
	}
	c.Unlock()
	// The item was written since the last read: see whose token it holds now. Only a hash of it is kept.
	secret, missing, ok := runAgyKeychain(program, true)
	c.Lock()
	defer c.Unlock()
	switch {
	case missing:
		c.stamp, c.dates, c.identity = "keychain:none", "", ""
	case ok:
		c.dates, c.identity = dates, agySignInIdentity(string(secret))
		c.stamp = "keychain:" + c.identity
	default:
		// The secret could not be read: fall back to the dates, as before #20670, and try again next time.
		c.stamp, c.dates, c.identity = dates, dates, ""
	}
	return c.stamp
}

// runAgyKeychain runs `security find-generic-password` for agy's item, with -w (the secret) when secret is set.
// missing reports that the item does not exist; ok that out holds an answer.
func runAgyKeychain(program string, secret bool) (out []byte, missing, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), agyKeychainWait)
	defer cancel()
	args := []string{"find-generic-password", "-s", agyKeychainService, "-a", agyKeychainAccount}
	if secret {
		args = append(args, "-w")
	}
	out, err := exec.CommandContext(ctx, program, args...).Output()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return out, false, true
	case errors.As(err, &exitErr) && exitErr.ExitCode() == agyKeychainMissing:
		return nil, true, false
	}
	return nil, false, false
}

// agyTokenFileStamp answers "file:<identity>" for the account in agy's token file, or "" without the file. A file
// that cannot be read is stamped by its metadata, which still changes with a new sign-in.
func agyTokenFileStamp(path string) string {
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		return "file:" + agySignInIdentity(string(data))
	case errors.Is(err, os.ErrNotExist):
		return ""
	}
	return fmt.Sprintf("stat:%+v", statAgyFileStamp(path))
}

const agyKeyringPrefix = "go-keyring-base64:"

// agySignInIdentity is who a stored agy token belongs to: hashes of its email and refresh token (an access-token
// refresh keeps both), or a hash of the whole value when it does not parse. Nothing in the clear leaves it.
func agySignInIdentity(text string) string {
	raw := strings.TrimSpace(text)
	doc := raw
	if rest, ok := strings.CutPrefix(raw, agyKeyringPrefix); ok {
		if b, err := base64.StdEncoding.DecodeString(rest); err == nil {
			doc = string(b)
		}
	}
	var value struct {
		Email        *string         `json:"id_token_email"`
		Token        json.RawMessage `json:"token"`
		RefreshToken *string         `json:"refresh_token"`
	}
	if json.Unmarshal([]byte(doc), &value) == nil {
		refresh := value.RefreshToken
		var token struct {
			RefreshToken *string `json:"refresh_token"`
		}
		if len(value.Token) > 0 && value.Token[0] == '{' && json.Unmarshal(value.Token, &token) == nil {
			refresh = token.RefreshToken
		}
		email, rt := agyDeref(value.Email), agyDeref(refresh)
		if email != "" || rt != "" {
			return "account:" + agySignInDigest(email) + ":" + agySignInDigest(rt)
		}
	}
	return "content:" + agySignInDigest(raw)
}

func agyDeref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func agySignInDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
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
