//go:build unix

package node

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/nwverse/persona/server/internal/node/managedworkspace"
)

const workspaceLockSurvivesCommand = true

func workspaceInheritLocks(cmd *exec.Cmd, locks []*os.File) {
	cmd.ExtraFiles = append(cmd.ExtraFiles, locks...)
}
func workspaceFileID(path string) (string, error) {
	return workspaceDirID(os.Lstat(path))
}
func workspaceRootID(root *os.Root) (string, error) {
	return workspaceDirID(root.Stat("."))
}
func workspaceDirID(st os.FileInfo, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("not a directory")
	}
	sys := st.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", sys.Dev, sys.Ino), nil
}
func workspaceSyncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func workspacePrivateDirectory(path, expected string, tighten bool) (bool, error) {
	if runtime.GOOS != "linux" {
		return false, nil
	}
	if expected == "" || managedworkspace.NoLinks(path) != nil {
		return false, os.ErrPermission
	}
	dir, err := os.OpenRoot(path)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	handle, err := dir.Open(".")
	if err != nil {
		return false, err
	}
	defer handle.Close()
	info, err := handle.Stat()
	id, err := workspaceDirID(info, err)
	uid := uint32(os.Geteuid())
	if err != nil || id != expected || info.Sys().(*syscall.Stat_t).Uid != uid {
		return false, os.ErrPermission
	}
	if info.Mode().Perm() != 0700 {
		if !tighten || handle.Chmod(0700) != nil {
			return false, os.ErrPermission
		}
		info, err = handle.Stat()
		if err != nil || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uid {
			return false, os.ErrPermission
		}
	}
	if current, err := workspaceFileID(path); err != nil || current != expected {
		return false, os.ErrPermission
	}
	return privateWorkspaceAncestors(path, uid, os.Lstat), nil
}

func privateWorkspaceAncestors(path string, uid uint32, stat func(string) (os.FileInfo, error)) bool {
	for parent := filepath.Dir(path); ; parent = filepath.Dir(parent) {
		info, err := stat(parent)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			return false
		}
		if owner := info.Sys().(*syscall.Stat_t).Uid; owner != uid && owner != 0 {
			return false
		}
		if filepath.Dir(parent) == parent {
			return true
		}
	}
}
