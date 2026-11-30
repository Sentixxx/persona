package node

import (
	"encoding/binary"
	"testing"
)

// procargs builds KERN_PROCARGS2 data as macOS lays it out: argc, the executable path, padding, the arguments, the
// environment, padding, then the kernel's own strings.
func procargs(argv, env []string) []byte {
	b := binary.NativeEndian.AppendUint32(nil, uint32(len(argv)))
	b = append(b, "/usr/local/bin/tool\x00\x00\x00\x00"...)
	for _, s := range append(append([]string{}, argv...), env...) {
		b = append(b, s...)
		b = append(b, 0)
	}
	return append(b, "\x00\x00\x00ptr_munge=0x1\x00executable_file=0x2,0x3\x00\x00"...)
}

// The environment is what follows the arguments up to the padding, NUL-terminated as /proc/<pid>/environ; the
// kernel's own strings after it are not part of it, and an empty argument does not end the arguments early.
func TestProcargsEnviron(t *testing.T) {
	env, err := procargsEnviron(procargs([]string{"claude", "", "--resume"}, []string{"CLAUDE_CONFIG_DIR=/p/a", "HOME=/h"}))
	if err != nil || env != "CLAUDE_CONFIG_DIR=/p/a\x00HOME=/h\x00" {
		t.Fatalf("environ = %q, %v", env, err)
	}
	if env, err := procargsEnviron(procargs([]string{"claude"}, nil)); err != nil || env != "" {
		t.Fatalf("no environment = %q, %v", env, err)
	}
	if pe := parseProcEnv(env); pe.ConfigDir != "/p/a" {
		t.Fatalf("parseProcEnv = %+v", pe)
	}
	if p, ok := codexProcessArgs(7, []string{"codex"}, "CODEX_HOME=/c\x00"+herdrPaneEnv+"=w1:p2\x00"); !ok || p.home != "/c" || p.pane != "w1:p2" {
		t.Fatalf("codexProcessArgs = %+v %v", p, ok)
	}
	full := procargs([]string{"claude", "--resume"}, []string{"A=1"})
	for _, cut := range [][]byte{nil, full[:3], full[:12], full[:28]} { // short, no path end, arguments cut off
		if _, err := procargsEnviron(cut); err == nil {
			t.Fatalf("no error for %q", cut)
		}
	}
	if _, err := procargsEnviron(binary.NativeEndian.AppendUint32(nil, 0)); err == nil {
		t.Fatal("no error for argc 0")
	}
}
