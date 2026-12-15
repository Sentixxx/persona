package node

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

var processCwdsIn = processCwdInside

type privateWorkspaceScan struct{}

// processCwdInside: some process other than this one has its working directory at dir or under it. macOS asks lsof,
// Linux reads /proc; elsewhere the node cannot tell, an error.
func processCwdInside(ctx context.Context, dir string) (bool, error) {
	d := realPath(filepath.Clean(dir))
	var cwds []string
	var err error
	switch runtime.GOOS {
	case "darwin":
		cwds, err = lsofCwds(ctx)
	case "linux":
		if ctx.Value(privateWorkspaceScan{}) == d {
			cwds, err = scanProcPaths("/proc", os.Readlink, strconv.Itoa(os.Geteuid()))
		} else {
			cwds, err = readProcCwds("/proc", os.Readlink)
		}
	default:
		return false, errors.New("no process listing on " + runtime.GOOS)
	}
	for _, cwd := range cwds {
		if within(realPath(filepath.Clean(cwd)), d) {
			return true, nil
		}
	}
	return false, err
}

// lsofCwds returns observed working directories and reports incomplete scans.
func lsofCwds(ctx context.Context) ([]string, error) {
	cmd := exec.CommandContext(ctx, "lsof", "-n", "-a", "-d", "cwd", "-Fpn")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errb.Len() != 0 && runErr == nil {
		runErr = errors.New("incomplete lsof process inventory")
	}
	cwds := parseLsofCwds(out.Bytes(), os.Getpid())
	if len(cwds) == 0 {
		if runErr == nil {
			runErr = errors.New("lsof did not provide a complete list of working directories")
		}
		return nil, runErr
	}
	return cwds, runErr
}

// parseLsofCwds reads lsof -Fpn output: p<pid> then n<path> lines; self's are left out.
func parseLsofCwds(out []byte, self int) []string {
	var cwds []string
	pid := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "p") && pid == 0:
			value, err := strconv.Atoi(line[1:])
			if err != nil || value <= 0 {
				return nil
			}
			pid = value
		case line == "fcwd" && pid != 0:
		case strings.HasPrefix(line, "n/") && pid != 0:
			if pid != self {
				cwds = append(cwds, line[1:])
			}
			pid = 0
		default:
			return nil
		}
	}
	if sc.Err() != nil || pid != 0 {
		return nil
	}
	return cwds
}

func readProcCwds(root string, readlink func(string) (string, error)) ([]string, error) {
	return scanProcPaths(root, readlink, "")
}

func scanProcPaths(root string, readlink func(string) (string, error), onlyUID string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	self := strconv.Itoa(os.Getpid())
	var cwds []string
	var incomplete error
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil || e.Name() == self {
			continue
		}
		pid := filepath.Join(root, e.Name())
		readPath := readlink
		if onlyUID != "" {
			other, err := processHasOtherUID(pid, onlyUID)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					incomplete = err
				}
				continue
			}
			if other {
				continue
			}
			readPath = privateProcessReadlink(pid, readlink)
		}
		cwd, err := readPath(filepath.Join(pid, "cwd"))
		if err == nil && cwd != "" {
			cwds = append(cwds, cwd)
			var files []string
			files, err = processOpenFiles(pid, readPath)
			cwds = append(cwds, files...)
		}
		if err != nil {
			if _, statErr := os.Stat(pid); !errors.Is(statErr, os.ErrNotExist) {
				incomplete = err
			}
		}
	}
	return cwds, incomplete
}

func privateProcessReadlink(pid string, readlink func(string) (string, error)) func(string) (string, error) {
	logged := false
	return func(path string) (string, error) {
		target, err := readlink(path)
		if !errors.Is(err, syscall.EACCES) && !errors.Is(err, syscall.EPERM) {
			return target, err
		}
		if !logged {
			comm, err := os.ReadFile(filepath.Join(pid, "comm"))
			if err != nil {
				comm = []byte("unknown")
			}
			log.Printf("workspace reclaim: private scan skipped unreadable link for pid=%s comm=%q", filepath.Base(pid), strings.TrimSuffix(string(comm), "\n"))
			logged = true
		}
		return "", nil
	}
}

func processHasOtherUID(pid, uid string) (bool, error) {
	info, err := os.Stat(pid)
	if err != nil {
		return false, err
	}
	owner := fileInfoSys(info, pid)
	if owner.ok && strconv.Itoa(owner.uid) != uid {
		return true, nil
	}
	if !owner.ok && runtime.GOOS == "linux" {
		return false, os.ErrPermission
	}
	status, err := os.ReadFile(filepath.Join(pid, "status"))
	if err != nil {
		return false, nil
	}
	for line := range strings.Lines(string(status)) {
		ids, found := strings.CutPrefix(line, "Uid:")
		if !found {
			continue
		}
		fields := strings.Fields(ids)
		if len(fields) != 4 {
			break
		}
		for _, active := range []string{fields[1], fields[3]} {
			value, err := strconv.ParseUint(active, 10, 32)
			if err != nil || strconv.FormatUint(value, 10) == uid {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}

func processOpenFiles(pid string, readlink func(string) (string, error)) ([]string, error) {
	dir := filepath.Join(pid, "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		link := filepath.Join(dir, entry.Name())
		path, err := readlink(link)
		if errors.Is(err, os.ErrNotExist) {
			if _, statErr := os.Lstat(link); errors.Is(statErr, os.ErrNotExist) {
				continue
			}
		}
		if err != nil {
			return files, err
		}
		if filepath.IsAbs(path) {
			files = append(files, path)
		}
	}
	return files, nil
}
