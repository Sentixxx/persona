package node

import (
	"os"

	"golang.org/x/sys/unix"
)

// agyPresenceLocks: macOS shows a process's open files only through libproc, so a herdr-core terminal's agy
// conversation stays unknown here; agyPresenceLockState below still guards the companion.
func agyPresenceLocks(pid int) string { return "" }

// agyPresenceLockState tests presence/<conversation>.lock without taking flock (#14561). macOS keeps flock and fcntl
// locks in one list per file, so F_GETLK answers a flock another process holds as a conflicting write lock, and asking
// takes no lock that a starting agy's LOCK_EX|LOCK_NB could meet (#18988). Without it an idle terminal agy looked free.
func agyPresenceLockState(path string) agyLockState {
	f, err := os.Open(path)
	if err != nil {
		if _, statErr := os.Stat(path); statErr != nil {
			return agyLockMissing
		}
		return agyLockUnknown
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.IsDir() {
		return agyLockMissing
	}
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0}
	if err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lk); err != nil {
		return agyLockUnknown
	}
	if lk.Type == unix.F_UNLCK {
		return agyLockFree
	}
	return agyLockHeld
}
