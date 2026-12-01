//go:build !windows

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordedSystemctlCall struct {
	bin  string
	args []string
}

type recordedProcessStart struct {
	argv       []string
	env        []string
	dir        string
	logPath    string
	viaSystemd bool
}

type fakeHerdrLauncher struct {
	hasSystemdUser bool
	version        int // systemd's, 0: not asked
	bins           map[string]string
	runSystemctlFn func(ctx context.Context, bin string, args ...string) ([]byte, error)
	startProcessFn func(argv, env []string, dir, logPath string, viaSystemd bool) (<-chan error, error)

	mu              sync.Mutex
	systemctlCalls  []recordedSystemctlCall
	processStarts   []recordedProcessStart
	lookPathQueries []string
}

func (f *fakeHerdrLauncher) ops() herdrLauncherOps {
	ops := f.baseOps()
	if f.version != 0 {
		ops.systemdVersion = func() int { return f.version }
	}
	return ops
}

func (f *fakeHerdrLauncher) baseOps() herdrLauncherOps {
	return herdrLauncherOps{
		hasSystemdUser: func() bool { return f.hasSystemdUser },
		lookPath: func(file string) (string, error) {
			f.mu.Lock()
			f.lookPathQueries = append(f.lookPathQueries, file)
			f.mu.Unlock()
			if p, ok := f.bins[file]; ok {
				return p, nil
			}
			return "", os.ErrNotExist
		},
		runSystemctl: func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			f.mu.Lock()
			f.systemctlCalls = append(f.systemctlCalls, recordedSystemctlCall{bin: bin, args: slices.Clone(args)})
			f.mu.Unlock()
			if f.runSystemctlFn != nil {
				return f.runSystemctlFn(ctx, bin, args...)
			}
			return nil, nil
		},
		startProcess: func(argv, env []string, dir, logPath string, viaSystemd bool) (<-chan error, error) {
			f.mu.Lock()
			f.processStarts = append(f.processStarts, recordedProcessStart{
				argv:       slices.Clone(argv),
				env:        slices.Clone(env),
				dir:        dir,
				logPath:    logPath,
				viaSystemd: viaSystemd,
			})
			f.mu.Unlock()
			if f.startProcessFn != nil {
				return f.startProcessFn(argv, env, dir, logPath, viaSystemd)
			}
			return make(chan error, 1), nil
		},
	}
}

func (f *fakeHerdrLauncher) calls() []recordedSystemctlCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.systemctlCalls)
}

func (f *fakeHerdrLauncher) starts() []recordedProcessStart {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.processStarts)
}

func setDefaultHerdrEnv(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SESSION", "")
	t.Setenv("HERDR_SOCKET_PATH", "")
}

func TestParseSystemdUnitState(t *testing.T) {
	cases := []struct {
		name             string
		out              string
		wantOK           bool
		wantManaged      bool
		wantActiveOrInit bool
	}{
		{
			name:             "enabled inactive",
			out:              "LoadState=loaded\nActiveState=inactive\nUnitFileState=enabled\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: false,
		},
		{
			name:             "static failed",
			out:              "LoadState=loaded\nActiveState=failed\nUnitFileState=static\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: false,
		},
		{
			name:             "enabled-runtime deactivating",
			out:              "LoadState=loaded\nActiveState=deactivating\nUnitFileState=enabled-runtime\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: false,
		},
		{
			name:             "enabled activating",
			out:              "LoadState=loaded\nActiveState=activating\nUnitFileState=enabled\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: true,
		},
		{
			name:             "enabled active",
			out:              "LoadState=loaded\nActiveState=active\nUnitFileState=enabled\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: true,
		},
		{
			name:             "disabled but activating",
			out:              "LoadState=loaded\nActiveState=activating\nUnitFileState=disabled\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: true,
		},
		{
			name:             "disabled and inactive",
			out:              "LoadState=loaded\nActiveState=inactive\nUnitFileState=disabled\n",
			wantOK:           true,
			wantManaged:      false,
			wantActiveOrInit: false,
		},
		{
			name:             "not-found",
			out:              "LoadState=not-found\nActiveState=inactive\nUnitFileState=\n",
			wantOK:           true,
			wantManaged:      false,
			wantActiveOrInit: false,
		},
		{
			name:             "masked",
			out:              "LoadState=masked\nActiveState=inactive\nUnitFileState=masked\n",
			wantOK:           true,
			wantManaged:      false,
			wantActiveOrInit: false,
		},
		{
			name:   "empty output",
			out:    "",
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, ok := parseSystemdUnitState(tc.out)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if got := st.managed(); got != tc.wantManaged {
				t.Fatalf("managed() = %v, want %v (state=%+v)", got, tc.wantManaged, st)
			}
			if got := st.activeOrStarting(); got != tc.wantActiveOrInit {
				t.Fatalf("activeOrStarting() = %v, want %v (state=%+v)", got, tc.wantActiveOrInit, st)
			}
		})
	}
}

func TestLaunchHerdrServerDelegatesToManagedSystemdUnit(t *testing.T) {
	cases := []struct {
		name          string
		unitFileState string
		activeState   string
	}{
		{name: "enabled inactive", unitFileState: "enabled", activeState: "inactive"},
		{name: "enabled failed", unitFileState: "enabled", activeState: "failed"},
		{name: "enabled deactivating", unitFileState: "enabled", activeState: "deactivating"},
		{name: "static inactive", unitFileState: "static", activeState: "inactive"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setDefaultHerdrEnv(t)
			fake := &fakeHerdrLauncher{
				hasSystemdUser: true,
				bins: map[string]string{
					"systemctl":   "/usr/bin/systemctl",
					"systemd-run": "/usr/bin/systemd-run",
				},
				runSystemctlFn: func(_ context.Context, _ string, args ...string) ([]byte, error) {
					if slices.Contains(args, "show") {
						return []byte("LoadState=loaded\nUnitFileState=" + tc.unitFileState + "\nActiveState=" + tc.activeState + "\n"), nil
					}
					return nil, nil
				},
			}
			exited, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops())
			if err != nil {
				t.Fatalf("launchHerdrServerWith: %v", err)
			}
			if exited != nil {
				t.Fatalf("exited channel = %v, want nil when delegated to systemd unit", exited)
			}
			if starts := fake.starts(); len(starts) != 0 {
				t.Fatalf("fallback process started despite managed systemd unit: %+v", starts)
			}
			calls := fake.calls()
			if len(calls) != 2 {
				t.Fatalf("systemctl calls = %+v, want 2 (show + start)", calls)
			}
			wantShow := []string{"--user", "show", "-p", "LoadState", "-p", "UnitFileState", "-p", "ActiveState", "--", herdrServiceUnit}
			if !slices.Equal(calls[0].args, wantShow) {
				t.Fatalf("show args = %q, want %q", calls[0].args, wantShow)
			}
			wantStart := []string{"--user", "start", herdrServiceUnit}
			if !slices.Equal(calls[1].args, wantStart) {
				t.Fatalf("start args = %q, want %q", calls[1].args, wantStart)
			}
		})
	}
}

func TestLaunchHerdrServerSkipsAlreadyActiveOrActivatingUnit(t *testing.T) {
	cases := []struct {
		name          string
		unitFileState string
		activeState   string
	}{
		{name: "enabled activating", unitFileState: "enabled", activeState: "activating"},
		{name: "enabled active", unitFileState: "enabled", activeState: "active"},
		{name: "enabled reloading", unitFileState: "enabled", activeState: "reloading"},
		{name: "enabled refreshing", unitFileState: "enabled", activeState: "refreshing"},
		{name: "disabled activating", unitFileState: "disabled", activeState: "activating"},
		{name: "disabled active", unitFileState: "disabled", activeState: "active"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setDefaultHerdrEnv(t)
			fake := &fakeHerdrLauncher{
				hasSystemdUser: true,
				bins: map[string]string{
					"systemctl":   "/usr/bin/systemctl",
					"systemd-run": "/usr/bin/systemd-run",
				},
				runSystemctlFn: func(_ context.Context, _ string, args ...string) ([]byte, error) {
					if slices.Contains(args, "show") {
						return []byte("LoadState=loaded\nUnitFileState=" + tc.unitFileState + "\nActiveState=" + tc.activeState + "\n"), nil
					}
					t.Errorf("unexpected systemctl call: %q", args)
					return nil, nil
				},
			}
			exited, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops())
			if err != nil {
				t.Fatalf("launchHerdrServerWith: %v", err)
			}
			if exited != nil {
				t.Fatalf("exited channel = %v, want nil", exited)
			}
			if calls := fake.calls(); len(calls) != 1 {
				t.Fatalf("systemctl calls = %+v, want only 1 show probe", calls)
			}
			if starts := fake.starts(); len(starts) != 0 {
				t.Fatalf("fallback process started while unit %s: %+v", tc.activeState, starts)
			}
		})
	}
}

func TestLaunchHerdrServerManagedUnitErrorsDoNotFallback(t *testing.T) {
	t.Run("systemctl start failure returns error without systemd-run", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if slices.Contains(args, "show") {
					return []byte("LoadState=loaded\nUnitFileState=enabled\nActiveState=failed\n"), nil
				}
				return []byte("Job for persona-herdr.service failed: start-limit-hit\n"), errors.New("exit status 1")
			},
		}
		_, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops())
		if err == nil {
			t.Fatal("expected error from systemctl start failure")
		}
		if !strings.Contains(err.Error(), herdrServiceUnit) || !strings.Contains(err.Error(), "start-limit-hit") {
			t.Fatalf("unexpected error: %v", err)
		}
		if starts := fake.starts(); len(starts) != 0 {
			t.Fatalf("must not fall back to systemd-run when managed unit fails: %+v", starts)
		}
	})

	t.Run("canceled context during probe does not fall back", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
				return nil, ctx.Err()
			},
		}
		_, err := launchHerdrServerWith(ctx, "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if starts := fake.starts(); len(starts) != 0 {
			t.Fatalf("must not fall back on canceled context: %+v", starts)
		}
	})
}

func TestLaunchHerdrServerFallbacks(t *testing.T) {
	t.Run("unit not-found falls back to systemd-run", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return []byte("LoadState=not-found\nUnitFileState=\nActiveState=inactive\n"), nil
			},
		}
		exited, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops())
		if err != nil || exited == nil {
			t.Fatalf("launchHerdrServerWith: exited=%v err=%v", exited, err)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd {
			t.Fatalf("starts = %+v, want 1 viaSystemd start", starts)
		}
		wantPrefix := []string{"/usr/bin/systemd-run", "--user", "--quiet", "--collect", "--unit=" + herdrUnit}
		if len(starts[0].argv) < len(wantPrefix) || !slices.Equal(starts[0].argv[:len(wantPrefix)], wantPrefix) {
			t.Fatalf("argv = %q, want prefix %q", starts[0].argv, wantPrefix)
		}
	})

	t.Run("disabled inactive unit falls back to systemd-run", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return []byte("LoadState=loaded\nUnitFileState=disabled\nActiveState=inactive\n"), nil
			},
		}
		if _, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("launchHerdrServerWith: %v", err)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd || starts[0].argv[0] != "/usr/bin/systemd-run" {
			t.Fatalf("starts = %+v, want systemd-run fallback", starts)
		}
	})

	t.Run("systemctl show error falls back to systemd-run", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return []byte("Failed to connect to bus\n"), errors.New("exit status 1")
			},
		}
		if _, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("launchHerdrServerWith: %v", err)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd {
			t.Fatalf("starts = %+v, want systemd-run fallback", starts)
		}
	})

	t.Run("no systemd user manager falls back to direct launch", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: false,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
		}
		if _, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("launchHerdrServerWith: %v", err)
		}
		if calls := fake.calls(); len(calls) != 0 {
			t.Fatalf("systemctl called without systemd user manager: %+v", calls)
		}
		starts := fake.starts()
		if len(starts) != 1 || starts[0].viaSystemd || starts[0].argv[0] != "/usr/bin/env" {
			t.Fatalf("starts = %+v, want direct /usr/bin/env launch", starts)
		}
	})

	t.Run("no systemctl or systemd-run falls back to direct launch", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins:           map[string]string{},
		}
		if _, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("launchHerdrServerWith: %v", err)
		}
		starts := fake.starts()
		if len(starts) != 1 || starts[0].viaSystemd || starts[0].argv[0] != "/usr/bin/env" {
			t.Fatalf("starts = %+v, want direct launch", starts)
		}
	})

	t.Run("custom HERDR_SESSION bypasses default systemd service", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		t.Setenv("HERDR_SESSION", "custom-ws")
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
		}
		if _, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("launchHerdrServerWith: %v", err)
		}
		if calls := fake.calls(); len(calls) != 0 {
			t.Fatalf("default systemd service queried for custom session: %+v", calls)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd || !slices.Contains(starts[0].argv, "--unit="+herdrUnitOf("custom-ws")) {
			t.Fatalf("starts = %+v, want transient unit for custom session", starts)
		}
	})

	t.Run("explicit HERDR_SOCKET_PATH bypasses default systemd service", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		t.Setenv("HERDR_SOCKET_PATH", "/tmp/custom-herdr.sock")
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
		}
		if _, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/custom-herdr.sock", fake.ops()); err != nil {
			t.Fatalf("launchHerdrServerWith: %v", err)
		}
		if calls := fake.calls(); len(calls) != 0 {
			t.Fatalf("default systemd service queried with explicit HERDR_SOCKET_PATH: %+v", calls)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd {
			t.Fatalf("starts = %+v, want systemd-run fallback", starts)
		}
	})
}

func TestEnsureHerdrConcurrentCallersWithManagedSystemdUnit(t *testing.T) {
	t.Run("enabled inactive invokes systemctl start once across concurrent callers", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		n, sock := downHerdrNode(t)

		var startCalls atomic.Int32
		var unitActive atomic.Bool
		startEntered := make(chan struct{}, 1)
		releaseStart := make(chan struct{})
		t.Cleanup(func() {
			select {
			case <-releaseStart:
			default:
				close(releaseStart)
			}
		})

		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if slices.Contains(args, "show") {
					if unitActive.Load() {
						return []byte("LoadState=loaded\nUnitFileState=enabled\nActiveState=active\n"), nil
					}
					return []byte("LoadState=loaded\nUnitFileState=enabled\nActiveState=inactive\n"), nil
				}
				if slices.Contains(args, "start") {
					startCalls.Add(1)
					select {
					case startEntered <- struct{}{}:
					default:
					}
					<-releaseStart
					unitActive.Store(true)
					serveSocket(t, sock)
					return nil, nil
				}
				return nil, nil
			},
		}

		prevLaunch, prevFind, prevWait := launchHerdr, findHerdr, herdrReadyWait
		launchHerdr = func(ctx context.Context, bin, s string) (<-chan error, error) {
			return launchHerdrServerWith(ctx, bin, s, fake.ops())
		}
		findHerdr = func(context.Context, string) string { return "/opt/test/bin/herdr" }
		herdrReadyWait = 5 * time.Second
		t.Cleanup(func() { launchHerdr, findHerdr, herdrReadyWait = prevLaunch, prevFind, prevWait })

		const callers = 8
		errs := make([]error, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = n.ensureHerdr(context.Background(), "concurrent-test")
			}()
		}

		select {
		case <-startEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for systemctl start")
		}
		close(releaseStart)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Errorf("caller %d: %v", i, err)
			}
		}
		if got := startCalls.Load(); got != 1 {
			t.Fatalf("systemctl start called %d times, want 1", got)
		}
		if starts := fake.starts(); len(starts) != 0 {
			t.Fatalf("systemd-run/direct start called %d times, want 0", len(starts))
		}
		if !herdrAlive(context.Background(), sock) {
			t.Fatal("herdr socket not alive after managed systemd start")
		}
	})

	t.Run("already activating skips start and waits for socket across concurrent callers", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		n, sock := downHerdrNode(t)

		var showCalls atomic.Int32
		var startCalls atomic.Int32
		probed := make(chan struct{}, 1)

		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if slices.Contains(args, "show") {
					showCalls.Add(1)
					select {
					case probed <- struct{}{}:
					default:
					}
					return []byte("LoadState=loaded\nUnitFileState=enabled\nActiveState=activating\n"), nil
				}
				if slices.Contains(args, "start") {
					startCalls.Add(1)
				}
				return nil, nil
			},
		}

		prevLaunch, prevFind, prevWait := launchHerdr, findHerdr, herdrReadyWait
		launchHerdr = func(ctx context.Context, bin, s string) (<-chan error, error) {
			return launchHerdrServerWith(ctx, bin, s, fake.ops())
		}
		findHerdr = func(context.Context, string) string { return "/opt/test/bin/herdr" }
		herdrReadyWait = 5 * time.Second
		t.Cleanup(func() { launchHerdr, findHerdr, herdrReadyWait = prevLaunch, prevFind, prevWait })

		const callers = 8
		errs := make([]error, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = n.ensureHerdr(context.Background(), "activating-test")
			}()
		}

		select {
		case <-probed:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for systemd unit probe")
		}
		// Simulate persona-herdr.service finishing its RestartSec startup and binding the socket.
		serveSocket(t, sock)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Errorf("caller %d: %v", i, err)
			}
		}
		if got := showCalls.Load(); got != 1 {
			t.Fatalf("systemctl show called %d times, want 1", got)
		}
		if got := startCalls.Load(); got != 0 {
			t.Fatalf("systemctl start called %d times while activating, want 0", got)
		}
		if starts := fake.starts(); len(starts) != 0 {
			t.Fatalf("systemd-run/direct start called %d times, want 0", len(starts))
		}
	})
}

// The transient herdr unit keeps running when one of its panes is OOM-killed, where systemd can be told so (#18675).
func TestLaunchHerdrServerTransientUnitOOMPolicy(t *testing.T) {
	for version, want := range map[int]bool{255: true, 243: true, 242: false} {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			version:        version,
			bins:           map[string]string{"systemd-run": "/usr/bin/systemd-run"},
		}
		if _, err := launchHerdrServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("systemd %d: %v", version, err)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd {
			t.Fatalf("systemd %d: starts = %+v", version, starts)
		}
		argv := starts[0].argv
		wantPrefix := []string{"/usr/bin/systemd-run", "--user", "--quiet", "--collect", "--unit=" + herdrUnit}
		if want {
			wantPrefix = append(wantPrefix, "-p", "OOMPolicy=continue")
		}
		if len(argv) < len(wantPrefix) || !slices.Equal(argv[:len(wantPrefix)], wantPrefix) || !want && slices.Contains(argv, "OOMPolicy=continue") {
			t.Fatalf("systemd %d: argv = %q, want prefix %q", version, argv, wantPrefix)
		}
	}
}
