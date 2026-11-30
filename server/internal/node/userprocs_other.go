//go:build !linux && !darwin

package node

import "errors"

// readProcArgv: there is no procfs to walk off Linux (macOS walks its process table, userprocs_darwin.go).
func readProcArgv(string, uint32) map[int][]string { return nil }

// readProcArgvChecked: neither the process table nor completeness can be read from procfs off Linux.
func readProcArgvChecked(string, uint32) (map[int][]string, bool) { return nil, false }

// readProcEnviron: the scans read environments here only on Linux and macOS.
func readProcEnviron(int) (string, error) { return "", errors.New("no process environments here") }
