//go:build windows

package node

import "os"

func agyDesktopFileOwnedByCurrentUser(info os.FileInfo) bool {
	return info != nil
}
