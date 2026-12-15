package node

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestProcCwdsPrivateWorkspaceSkipsRealForeignProcess(t *testing.T) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		pid := filepath.Join("/proc", entry.Name())
		info, err := os.Stat(pid)
		if err != nil || info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) {
			continue
		}
		root := t.TempDir()
		if err := os.Symlink(pid, filepath.Join(root, entry.Name())); err != nil {
			t.Fatal(err)
		}
		if _, err := scanProcPaths(root, func(path string) (string, error) {
			t.Fatalf("readlink on foreign process: %s", path)
			return "", os.ErrPermission
		}, strconv.Itoa(os.Geteuid())); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Skip("no process owned by another UID is visible")
}

func TestProcCwdsPrivateWorkspaceWithoutStatus(t *testing.T) {
	root := t.TempDir()
	pid := filepath.Join(root, "99999999")
	if err := os.MkdirAll(filepath.Join(pid, "fd"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pid, "fd", "4"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := scanProcPaths(root, func(path string) (string, error) {
		t.Fatalf("readlink on foreign process without status: %s", path)
		return "", os.ErrPermission
	}, strconv.Itoa(os.Geteuid()+1)); err != nil {
		t.Fatal(err)
	}
	for _, inaccessible := range []string{"cwd", "4"} {
		_, err := scanProcPaths(root, func(path string) (string, error) {
			if filepath.Base(path) == inaccessible {
				return "", os.ErrPermission
			}
			return "/elsewhere", nil
		}, strconv.Itoa(os.Geteuid()))
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("missing permission error for same-UID %s: %v", inaccessible, err)
		}
	}
}

func TestProcCwdsPrivateWorkspaceRequiresObservableOwner(t *testing.T) {
	root := t.TempDir()
	pid := filepath.Join(root, "99999999")
	if err := os.Symlink(pid, pid); err != nil {
		t.Fatal(err)
	}
	_, err := scanProcPaths(root, func(path string) (string, error) {
		t.Fatalf("readlink before checking ownership: %s", path)
		return "", os.ErrPermission
	}, strconv.Itoa(os.Geteuid()))
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("missing owner lookup error: %v", err)
	}
}

func TestProcCwdsPrivateWorkspaceDeniedReadlink(t *testing.T) {
	root := t.TempDir()
	pid := filepath.Join(root, "99999999")
	if err := os.MkdirAll(filepath.Join(pid, "fd"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pid, "comm"), []byte("sshd\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, fd := range []string{"3", "4", "5"} {
		if err := os.WriteFile(filepath.Join(pid, "fd", fd), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	uid := strconv.Itoa(os.Geteuid())
	for _, errno := range []syscall.Errno{syscall.EACCES, syscall.EPERM} {
		for _, denied := range []string{"cwd", "fd"} {
			t.Run(denied+"/"+errno.Error(), func(t *testing.T) {
				read := func(path string) (string, error) {
					if filepath.Base(path) == "cwd" {
						if denied == "fd" {
							return "/elsewhere", nil
						}
					} else if denied == "cwd" {
						t.Error("inspected descriptors after denied cwd")
					} else if filepath.Base(path) == "5" {
						return "/workspace/open", nil
					}
					return "", &os.PathError{Op: "readlink", Path: path, Err: errno}
				}
				var output strings.Builder
				previous := log.Writer()
				log.SetOutput(&output)
				paths, err := scanProcPaths(root, read, uid)
				log.SetOutput(previous)
				var want []string
				if denied == "fd" {
					want = []string{"/elsewhere", "/workspace/open"}
				}
				if err != nil || !slices.Equal(paths, want) {
					t.Fatalf("private scan: %v, %v", paths, err)
				}
				if strings.Count(output.String(), `pid=99999999 comm="sshd"`) != 1 {
					t.Fatalf("expected one logged process, got %q", output.String())
				}
				if _, err := readProcCwds(root, read); !errors.Is(err, errno) {
					t.Fatalf("shared scan lost permission error: %v", err)
				}
			})
		}
	}
	if _, err := scanProcPaths(root, func(string) (string, error) { return "", syscall.EIO }, uid); !errors.Is(err, syscall.EIO) {
		t.Fatalf("private scan lost I/O error: %v", err)
	}
}

func TestPrivateWorkspaceRequiresProtectedAncestors(t *testing.T) {
	parent := workspaceTemp(t)
	child := filepath.Join(parent, "workspace")
	stat := func(string) (os.FileInfo, error) { return os.Lstat(parent) }
	uid := uint32(os.Geteuid())
	if !privateWorkspaceAncestors(child, uid, stat) {
		t.Fatal("private ancestors rejected")
	}
	if uid != 0 && privateWorkspaceAncestors(child, uid+1, stat) {
		t.Fatal("foreign-owned ancestor trusted")
	}
	for _, mode := range []os.FileMode{0720, 0702, 0777 | os.ModeSticky} {
		if err := os.Chmod(parent, mode); err != nil {
			t.Fatal(err)
		}
		if privateWorkspaceAncestors(child, uid, stat) {
			t.Fatalf("writable ancestor trusted at mode %v", mode)
		}
	}
}

func TestSafeReclaimRechecksPrivateWorkspacePermissions(t *testing.T) {
	for _, layout := range []repository.Layout{repository.LayoutContainer, repository.LayoutRoot} {
		t.Run(string(layout), func(t *testing.T) {
			node, _, req, ready := reclaimWorkspace(t, layout, workspaceRemote(t, "trunk"))
			root := ready.Plan.RootPath
			if info, err := os.Stat(root); err != nil || info.Mode().Perm() != 0700 {
				t.Fatalf("new workspace permissions: %v, %v", info, err)
			}
			if err := os.Chmod(root, 0755); err != nil {
				t.Fatal(err)
			}
			scans := 0
			stubProcesses(t, func(ctx context.Context, path string) (bool, error) {
				scans++
				if info, err := os.Stat(root); err != nil || info.Mode().Perm() != 0700 {
					t.Fatalf("workspace still exposed at scan: %v, %v", info, err)
				}
				if err := os.Chmod(root, 0755); err != nil {
					t.Fatal(err)
				}
				return false, nil
			})
			got := workspaceCall(t, node, taskworkspace.ReclaimMethod, req)
			if scans != 1 || got.Error == nil || got.Error.Code != "worktree_process_unobservable" || storagePathMissing(ready.Repositories[0].Path) {
				t.Fatalf("permissions changed during scan: %d scans, %v", scans, got.Error)
			}
		})
	}
}

func TestPrivateWorkspaceOnlyTightensTheRecordedDirectory(t *testing.T) {
	root := workspaceTemp(t)
	identity, err := workspaceFileID(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(workspaceTemp(t), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := workspacePrivateDirectory(alias, identity, true); err == nil {
		t.Fatal("followed a symlink")
	}
	if _, err := workspacePrivateDirectory(root, "replaced", true); err == nil {
		t.Fatal("accepted an unrecorded directory")
	}
	if info, err := os.Stat(root); err != nil || info.Mode().Perm() != 0755 {
		t.Fatal("changed permissions before verifying ownership")
	}
	if _, err := workspacePrivateDirectory(root, identity, false); err == nil {
		t.Fatal("accepted an exposed directory")
	}
	if _, err := workspacePrivateDirectory(root, identity, true); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(root); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("permissions were not tightened")
	}
}
