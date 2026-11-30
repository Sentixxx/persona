//go:build !darwin

package node

import "errors"

// sysctlProcs is macOS's process listing (ports_sysctl_darwin.go); Linux reads /proc, Windows takes a Toolhelp snapshot.
func sysctlProcs() (map[int]proc, error) { return nil, errors.New("no kern.proc process table here") }
