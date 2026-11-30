package nodeupdate

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	officialSignTimeout = 5 * time.Second
)

// macAppBundleUpdate is the reason a launchd node inside a macOS .app bundle gives: replacing that single binary
// breaks the bundle seal. The hub translates it by this original text (devices-deploy.node_mac_app_bundle).
const macAppBundleUpdate = "常驻 node 位于 macOS .app 应用包内，不能原地替换单个二进制文件：请更新或重新安装完整的 Persona Link.app"

var officialRequirement = func(ctx context.Context, path string) ([]byte, error) {
	return exec.CommandContext(ctx, "/usr/bin/codesign", "-d", "-r-", path).CombinedOutput()
}

var officialVerify = func(ctx context.Context, path string) error {
	return exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--strict", path).Run()
}

// OfficialSigned says whether path already carries a certificate-backed
// designated requirement, not merely an ad-hoc cdhash. It deliberately does
// not select a particular team: that is the release publisher's trust policy,
// not proof by itself that this package is authentic.
func OfficialSigned(ctx context.Context, path string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	out, err := officialRequirement(ctx, path)
	if err != nil {
		return false
	}
	text := string(out)
	if !strings.Contains(text, "designated => identifier ") || !strings.Contains(text, "certificate") || strings.Contains(text, "cdhash") {
		return false
	}
	return officialVerify(ctx, path) == nil
}

// preserveOfficial keeps a certificate-backed signature already on a binary.
// A configured local certificate is not a license to replace another valid
// signature, and ad-hoc re-signing would break the release's permission grants.
func preserveOfficial(ctx context.Context, path string) bool {
	return OfficialSigned(ctx, path)
}

// InAppBundle reports whether path resides inside a macOS .app bundle directory.
func InAppBundle(path string) bool {
	return inAppBundle(path)
}

// inAppBundle reports whether path resides inside a macOS .app bundle directory.
func inAppBundle(path string) bool {
	if path == "" {
		return false
	}
	for dir := filepath.Dir(filepath.Clean(path)); ; {
		base := filepath.Base(dir)
		if len(base) > len(".app") && strings.HasSuffix(strings.ToLower(base), ".app") {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

var errOfficialSignature = errors.New("the official signed binary did not verify")
