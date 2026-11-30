//go:build darwin

package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

// kinfo is one kern.proc entry as the kernel fills it, for what sysctlProcs reads.
func kinfo(pid, ppid int, start int64, comm string, tty int32) unix.KinfoProc {
	var kp unix.KinfoProc
	kp.Proc.P_pid = int32(pid)
	kp.Proc.P_starttime = unix.Timeval{Sec: start / 1e6, Usec: int32(start % 1e6)}
	copy(kp.Proc.P_comm[:], comm)
	kp.Eproc.Ppid = int32(ppid)
	kp.Eproc.Tdev = tty
	return kp
}

// argvReader answers kern.procargs2 from a table and counts the reads per pid.
type argvReader struct {
	argv  map[int][]string
	reads map[int]int
}

func (r *argvReader) read(pid int) ([]string, error) {
	r.reads[pid]++
	if a, ok := r.argv[pid]; ok {
		return a, nil
	}
	return nil, errors.New("not readable")
}

const sec = int64(1e6) // a second in the cache's microseconds

// The name is argv[0]'s base name, as ps's comm, not the kernel's p_comm (Claude Code's native binary is a file named
// for its version); a process whose arguments cannot be read is named by p_comm; the kernel (pid 0) is not listed.
func TestProcNamesTable(t *testing.T) {
	c := &procNameCache{byPID: map[int]procEntry{}}
	r := &argvReader{argv: map[int][]string{
		900: {"-zsh"},
		950: {"/Users/me/.local/bin/claude", "--resume"},
		960: {"npm exec vite --port 5173"},
	}, reads: map[int]int{}}
	now := 1000 * sec
	kps := []unix.KinfoProc{
		kinfo(0, 0, 0, "kernel_task", -1),
		kinfo(1, 0, 0, "launchd", -1),
		kinfo(900, 1, 100*sec, "zsh", 3),
		kinfo(950, 900, 100*sec, "2.1.330", 3),
		kinfo(960, 950, 100*sec, "node", 3),
	}
	procs := c.table(kps, now, r.read, func() map[int32]string { return map[int32]string{3: "ttys003"} })
	want := map[int]proc{
		1:   {ppid: 0, tty: "", cmd: "launchd"},
		900: {ppid: 1, tty: "ttys003", cmd: "-zsh"},
		950: {ppid: 900, tty: "ttys003", cmd: "claude"},
		960: {ppid: 950, tty: "ttys003", cmd: "npm exec vite --port 5173"},
	}
	if len(procs) != len(want) {
		t.Fatalf("listed %d processes, want %d: %+v", len(procs), len(want), procs)
	}
	for pid, w := range want {
		if procs[pid] != w {
			t.Errorf("pid %d = %+v, want %+v", pid, procs[pid], w)
		}
	}
}

// A settled process's name is read once; a young one's on every listing (it may still rename itself); an exec (new
// p_comm) or a reused pid (new start) reads it again; an exited process is forgotten.
func TestProcNamesKeptPerProcess(t *testing.T) {
	c := &procNameCache{byPID: map[int]procEntry{}}
	r := &argvReader{argv: map[int][]string{10: {"/bin/zsh"}, 20: {"node"}}, reads: map[int]int{}}
	ttys := func() map[int32]string { return map[int32]string{} }
	now := 1000 * sec
	old, young := now-60*sec, now-5*sec
	list := func(kps ...unix.KinfoProc) map[int]proc { return c.table(kps, now, r.read, ttys) }

	list(kinfo(10, 1, old, "zsh", -1), kinfo(20, 1, young, "node", -1))
	list(kinfo(10, 1, old, "zsh", -1), kinfo(20, 1, young, "node", -1))
	if r.reads[10] != 1 || r.reads[20] != 2 {
		t.Fatalf("reads: settled %d (want 1), young %d (want 2)", r.reads[10], r.reads[20])
	}

	r.argv[20] = []string{"npm exec vite"} // the young process renamed itself
	if got := list(kinfo(10, 1, old, "zsh", -1), kinfo(20, 1, young, "node", -1))[20].cmd; got != "npm exec vite" {
		t.Fatalf("renamed young process = %q", got)
	}

	r.argv[10] = []string{"/Users/me/.local/bin/claude"} // zsh exec'd claude: same pid and start, new p_comm
	if got := list(kinfo(10, 1, old, "2.1.330", -1))[10].cmd; got != "claude" {
		t.Fatalf("after exec = %q", got)
	}
	if _, kept := c.byPID[20]; kept {
		t.Fatal("an exited process is still kept")
	}

	r.argv[10] = []string{"/bin/sleep"} // pid 10 reused by another process with the same file name
	if got := list(kinfo(10, 1, now-40*sec, "2.1.330", -1))[10].cmd; got != "sleep" {
		t.Fatalf("reused pid = %q", got)
	}

	delete(r.argv, 10) // arguments not readable: the kernel's name, as ps shows it
	if got := list(kinfo(10, 1, now-50*sec, "launchd", -1))[10].cmd; got != "launchd" {
		t.Fatalf("unreadable arguments = %q", got)
	}

	r.argv[30] = []string{"claude"} // a claude that exited and was not reaped: named as ps names it, kept or not
	live := kinfo(30, 1, old, "2.1.330", -1)
	list(live)
	zombie := live
	zombie.Proc.P_stat = darwinZombie
	if got := list(zombie)[30].cmd; got != "<defunct>" {
		t.Fatalf("zombie = %q", got)
	}
}

// Terminals are named from /dev; an unknown device rereads /dev at most once per listing and is looked for again
// only when another new device appears; no controlling terminal is "".
func TestProcNamesTerminals(t *testing.T) {
	c := &procNameCache{byPID: map[int]procEntry{}}
	r := &argvReader{argv: map[int][]string{}, reads: map[int]int{}}
	dev := map[int32]string{3: "ttys003"}
	scans := 0
	readTTYs := func() map[int32]string {
		scans++
		out := map[int32]string{}
		for k, v := range dev {
			out[k] = v
		}
		return out
	}
	now := 1000 * sec
	list := func(kps ...unix.KinfoProc) map[int]proc { return c.table(kps, now, r.read, readTTYs) }

	got := list(kinfo(10, 1, 0, "a", 3), kinfo(11, 1, 0, "b", 99), kinfo(12, 1, 0, "c", 98), kinfo(13, 1, 0, "d", -1))
	if got[10].tty != "ttys003" || got[11].tty != "" || got[12].tty != "" || got[13].tty != "" || scans != 1 {
		t.Fatalf("ttys %+v after %d /dev scans", got, scans)
	}
	list(kinfo(11, 1, 0, "b", 99))
	if scans != 1 {
		t.Fatalf("a device already looked for rescanned /dev (%d scans)", scans)
	}
	dev[7] = "ttys007"
	if got := list(kinfo(14, 1, 0, "e", 7)); got[14].tty != "ttys007" || scans != 2 {
		t.Fatalf("new terminal %+v after %d scans", got[14], scans)
	}
}

// On this Mac: a child started with its own argv[0] is listed by that name, under this process, exactly as ps lists
// it; and the table agrees with ps for every process of this user that did not change between two listings (another
// user's arguments are readable only to ps, which runs as root: those are named by the kernel's 16-byte name).
func TestSysctlProcsMatchesPs(t *testing.T) {
	cmd := &exec.Cmd{Path: "/bin/sleep", Args: []string{"/no/such/dir/claude", "60"}}
	if err := cmd.Start(); err != nil { // Start returns once the child has exec'd
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	child := cmd.Process.Pid

	before, err := sysctlProcs()
	if err != nil {
		t.Fatal(err)
	}
	ps, err := psProcs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	after, err := sysctlProcs()
	if err != nil {
		t.Fatal(err)
	}
	if p := before[child]; p.cmd != "claude" || p.ppid != os.Getpid() || p != ps[child] {
		t.Fatalf("child: sysctl %+v, ps %+v (want claude under %d)", p, ps[child], os.Getpid())
	}
	mine, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	same, differ := 0, 0
	for i := range mine {
		pid := int(mine[i].Proc.P_pid)
		p, q := before[pid], ps[pid]
		if _, ok := ps[pid]; !ok || after[pid] != p {
			continue // started, exited or changed between the listings
		}
		if p == q {
			same++
			continue
		}
		differ++
		if differ <= 5 {
			t.Logf("pid %d: sysctl %+v, ps %+v", pid, p, q)
		}
	}
	// A process may rename itself after its name was kept (procNameSettle), so one may differ now and then.
	if same == 0 || differ > same/100 {
		t.Fatalf("%d processes agree with ps, %d differ", same, differ)
	}
}
