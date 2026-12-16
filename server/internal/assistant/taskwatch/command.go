package taskwatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/taskwatch/taskwatchwire"
)

// CommandProtocolVersion is the version CommandRequest carries.
const CommandProtocolVersion = taskwatchwire.CommandProtocolVersion

// The command provider protocol lets a program on the manager's machine observe objects the built-in providers
// cannot (an internal code review platform, an internal ticket system) with no core change. The owner lists it in
// manager.json:
//
//	"watch_providers": [{"name": "review-cli", "kinds": ["mr_status"], "hosts": ["review.example.com"],
//	                     "command": ["/usr/local/bin/review-watch"], "timeout_seconds": 20}]
//
// For each observation the manager runs command (no shell) with one JSON CommandRequest on stdin and reads one JSON
// CommandResponse from stdout (at most 256 KiB). A non-zero exit or an "error" field is a failed read, retried on the
// next pass. For mr_status the program answers a snapshot and the core diffs it; for extension_watch it answers its
// own cursor and, when something changed, an event.

// CommandRunner runs argv with stdin and returns its stdout.
type CommandRunner func(ctx context.Context, argv []string, stdin []byte) ([]byte, error)

const maxCommandOutput = 256 << 10

// ExecRunner runs the program directly (no shell), bounding its output.
func ExecRunner(ctx context.Context, argv []string, stdin []byte) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr limitedBuffer
	stdout.limit, stderr.limit = maxCommandOutput, 2048
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if stdout.over {
		return nil, errors.New("output exceeds 256 KiB")
	}
	return stdout.Bytes(), nil
}

// limitedBuffer keeps at most limit bytes. It holds its buffer in a field, not embedded: an embedded bytes.Buffer
// would promote ReadFrom, which io.Copy prefers over Write, and bypass the limit.
type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buf.Len(); len(p) > room {
		b.over = true
		if room > 0 {
			b.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *limitedBuffer) String() string { return b.buf.String() }

var _ io.Writer = (*limitedBuffer)(nil)

// ValidateCommand checks one configured provider.
func ValidateCommand(c CommandConfig) error {
	if !opaqueID(c.Name) {
		return fmt.Errorf("watch provider %q: name (letters, digits, '_' or '-')", c.Name)
	}
	if len(c.Command) == 0 || !filepath.IsAbs(c.Command[0]) {
		return fmt.Errorf("watch provider %s: command must start with an absolute program path", c.Name)
	}
	if len(c.Kinds) == 0 {
		return fmt.Errorf("watch provider %s: kinds (mr_status, extension_watch)", c.Name)
	}
	for _, k := range c.Kinds {
		if k != KindMRStatus && k != KindExtension {
			return fmt.Errorf("watch provider %s: kind %q (mr_status or extension_watch)", c.Name, k)
		}
	}
	if slices.Contains(c.Kinds, KindMRStatus) && len(c.Hosts) == 0 {
		return fmt.Errorf("watch provider %s: an mr_status provider names its hosts", c.Name)
	}
	if c.TimeoutSeconds < 0 || c.TimeoutSeconds > 120 {
		return fmt.Errorf("watch provider %s: timeout_seconds 1-120", c.Name)
	}
	return nil
}

// ValidCommands are the configured providers that pass Validate; the rest are reported through logf.
func ValidCommands(in []CommandConfig, logf func(string, ...any)) []CommandConfig {
	var out []CommandConfig
	for _, c := range in {
		if err := ValidateCommand(c); err != nil {
			if logf != nil {
				logf("task watches: %v (ignored)", err)
			}
			continue
		}
		out = append(out, c)
	}
	return out
}

func serves(c CommandConfig, kind string) bool { return slices.Contains(c.Kinds, kind) }

func claims(c CommandConfig, host string) bool {
	for _, h := range c.Hosts {
		if strings.EqualFold(strings.TrimSpace(h), host) {
			return true
		}
	}
	return false
}

func callCommand(ctx context.Context, c CommandConfig, run CommandRunner, req CommandRequest) (CommandResponse, error) {
	if run == nil {
		run = ExecRunner
	}
	in, err := json.Marshal(req)
	if err != nil {
		return CommandResponse{}, err
	}
	timeout := time.Duration(c.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := run(cctx, c.Command, in)
	if err != nil {
		return CommandResponse{}, fmt.Errorf("watch provider %s: %w", c.Name, err)
	}
	var resp CommandResponse
	if err := json.Unmarshal(bytes.TrimSpace(out), &resp); err != nil {
		return CommandResponse{}, fmt.Errorf("watch provider %s: answer is not a JSON response: %w", c.Name, err)
	}
	if resp.Error != "" {
		return CommandResponse{}, fmt.Errorf("watch provider %s: %s", c.Name, clip(resp.Error, 300))
	}
	return resp, nil
}
