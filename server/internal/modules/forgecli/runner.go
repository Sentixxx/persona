package forgecli

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const maxOutputBytes = 1 << 20

var (
	errOutputLimit = errors.New("forge CLI output exceeded 1 MiB")
	errCommand     = errors.New("forge CLI command failed")
)

type authExpiredError struct{}

func (authExpiredError) Error() string { return "forge CLI authentication expired" }

type commandRunner struct {
	slots   chan struct{}
	timeout time.Duration
	auth    []authPattern
}

func newRunner(p provider) *commandRunner {
	return &commandRunner{slots: make(chan struct{}, p.concurrency), timeout: p.timeout, auth: p.authPatterns}
}

func (r *commandRunner) run(ctx context.Context, argv []string) ([]byte, error) {
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, expire := context.WithTimeout(ctx, r.timeout)
	defer expire()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	stdout := cappedOutput{cancel: cancel}
	stderr := cappedOutput{cancel: cancel}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := runGroup(ctx, cmd)
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	if r.authExpired(stdout.buf.Bytes(), stderr.buf.Bytes()) {
		return nil, authExpiredError{}
	}
	if err != nil {
		// The invocation and the raw output can contain credentials.
		return nil, errCommand
	}
	return stdout.buf.Bytes(), nil
}

func (r *commandRunner) authExpired(stdout, stderr []byte) bool {
	for _, pattern := range r.auth {
		for _, output := range [][]byte{stderr, stdout} {
			if pattern.regex != nil && pattern.regex.Match(output) ||
				pattern.literal != "" && bytes.Contains(output, []byte(pattern.literal)) {
				return true
			}
		}
	}
	return false
}

type cappedOutput struct {
	buf    bytes.Buffer
	cancel context.CancelCauseFunc
}

func (o *cappedOutput) Write(p []byte) (int, error) {
	kept := min(len(p), maxOutputBytes-o.buf.Len())
	_, _ = o.buf.Write(p[:kept])
	if kept < len(p) {
		o.cancel(errOutputLimit)
	}
	return len(p), nil
}

func bindArgs(template []string, thread, body string) []string {
	args := slices.Clone(template)
	for i := range args {
		switch args[i] {
		case "{thread}":
			args[i] = thread
		case "{body}":
			args[i] = body
		default:
			if bodyValueFlag.MatchString(args[i]) {
				args[i] = strings.TrimSuffix(args[i], "{body}") + body
			}
		}
	}
	return args
}
