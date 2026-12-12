package node

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCopyIntoAFolder(t *testing.T) {
	n, home := testNode(t)
	makeFile(t, filepath.Join(home, "proj", "a.txt"), "a")
	makeFile(t, filepath.Join(home, "proj", "src", "b.go"), "package b")
	makeFile(t, filepath.Join(home, "proj", "src", "id_rsa"), "secret")
	if err := os.Chmod(filepath.Join(home, "proj", "src", "b.go"), 0o751); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink("b.go", filepath.Join(home, "proj", "src", "link")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(home, "dest"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := makeCall(t, n, "file.copy", map[string]any{"paths": []string{"~/proj/a.txt", "~/proj/src"}, "dir": "~/dest"})
	if err != nil {
		t.Fatal(err)
	}
	copied := out["copied"].([]any)
	if len(copied) != 2 || copied[1].(map[string]any)["to"] != "~/dest/src" {
		t.Fatalf("copied %v", copied)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "dest", "src", "b.go")); string(b) != "package b" {
		t.Fatalf("b.go holds %q", b)
	}
	if st, _ := os.Stat(filepath.Join(home, "dest", "src", "b.go")); runtime.GOOS != "windows" && st.Mode().Perm() != 0o751 {
		t.Fatalf("mode %o, want 751", st.Mode().Perm())
	}
	if _, err := os.Lstat(filepath.Join(home, "dest", "src", "id_rsa")); !os.IsNotExist(err) {
		t.Fatal("a key was copied")
	}
	if runtime.GOOS != "windows" {
		if target, err := os.Readlink(filepath.Join(home, "dest", "src", "link")); err != nil || target != "b.go" {
			t.Fatalf("the link is %q, %v", target, err)
		}
	}
	// The originals stay.
	if _, err := os.Stat(filepath.Join(home, "proj", "src", "b.go")); err != nil {
		t.Fatal("the source went away")
	}

	// A taken name: refused before anything is copied, unless keep or replace.
	makeFile(t, filepath.Join(home, "proj", "c.txt"), "c")
	_, err = makeCall(t, n, "file.copy", map[string]any{"paths": []string{"~/proj/c.txt", "~/proj/a.txt"}, "dir": "~/dest"})
	wantCode(t, err, proto.CodeExists)
	if _, err := os.Stat(filepath.Join(home, "dest", "c.txt")); !os.IsNotExist(err) {
		t.Fatal("part of a refused copy was made")
	}
	out, err = makeCall(t, n, "file.copy", map[string]any{"paths": []string{"~/proj/a.txt"}, "dir": "~/dest", "conflict": "keep"})
	if err != nil || out["copied"].([]any)[0].(map[string]any)["to"] != "~/dest/a 2.txt" {
		t.Fatalf("keep = %v, %v", out, err)
	}
	skipOnRecycleBin(t)
	makeFile(t, filepath.Join(home, "proj", "a.txt"), "new a")
	if _, err := makeCall(t, n, "file.copy", map[string]any{"paths": []string{"~/proj/a.txt"}, "dir": "~/dest", "conflict": "replace"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "dest", "a.txt")); string(b) != "new a" {
		t.Fatalf("replace left %q", b)
	}
	// A folder is never replaced.
	_, err = makeCall(t, n, "file.copy", map[string]any{"paths": []string{"~/proj/src"}, "dir": "~/dest", "conflict": "replace"})
	wantCode(t, err, proto.CodeExists)
}

func TestDuplicateAndLimits(t *testing.T) {
	n, home := testNode(t)
	makeFile(t, filepath.Join(home, "proj", "notes.md"), "n")
	makeFile(t, filepath.Join(home, "proj", "sub", "x"), "x")
	out, err := makeCall(t, n, "file.copy", map[string]any{"paths": []string{"~/proj/notes.md", "~/proj/sub"}, "dir": "~/proj", "conflict": "keep"})
	if err != nil {
		t.Fatal(err)
	}
	got := out["copied"].([]any)
	if got[0].(map[string]any)["to"] != "~/proj/notes 2.md" || got[1].(map[string]any)["to"] != "~/proj/sub 2" {
		t.Fatalf("duplicates named %v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "proj", "sub 2", "x")); string(b) != "x" {
		t.Fatal("the folder's copy is not whole")
	}
	_, err = makeCall(t, n, "file.copy", map[string]any{"paths": []string{"~/proj"}, "dir": "~/proj/sub", "conflict": "keep"})
	if err == nil {
		t.Fatal("a folder was copied into itself")
	}
	if err := os.MkdirAll(filepath.Join(home, "Library"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = makeCall(t, n, "file.copy", map[string]any{"paths": []string{"~/proj/notes.md"}, "dir": "~/Library"})
	wantCode(t, err, proto.CodeReadOnly)
	_, err = makeCall(t, n, "file.copy", map[string]any{"paths": []string{"~/proj/nope"}, "dir": "~/proj"})
	wantCode(t, err, proto.CodeNotFound)
}

func TestCopyAndMoveSameInodeCaseInsensitiveSelfGuards(t *testing.T) {
	skipOnRecycleBin(t)
	n, home := writeNode(t)

	// Probe whether the test filesystem is case-insensitive (macOS APFS, Windows NTFS, etc.).
	upperDir := filepath.Join(home, "CaseProj")
	makeFile(t, filepath.Join(upperDir, "Sub", "a.txt"), "hello")
	lowerDir := filepath.Join(home, "caseproj")
	stUpper, errU := os.Stat(upperDir)
	stLower, errL := os.Stat(lowerDir)
	if errU != nil || errL != nil || !os.SameFile(stUpper, stLower) {
		t.Skip("filesystem is case-sensitive")
	}

	// 1. file.copy must refuse copying ~/caseproj into ~/CaseProj/Sub (descendant with different casing).
	if _, err := makeCall(t, n, "file.copy", map[string]any{
		"paths": []string{"~/caseproj"},
		"dir":   "~/CaseProj/Sub",
	}); err == nil || !strings.Contains(err.Error(), "can't be copied into itself") {
		t.Fatalf("expected self-copy refusal for case-mismatched descendant, got: %v", err)
	}

	// 2. file.copy must refuse copying ~/caseproj into ~/CaseProj (same dir with different casing, even with conflict=keep).
	if _, err := makeCall(t, n, "file.copy", map[string]any{
		"paths":    []string{"~/caseproj"},
		"dir":      "~/CaseProj",
		"conflict": proto.UploadConflictKeep,
	}); err == nil || !strings.Contains(err.Error(), "can't be copied into itself") {
		t.Fatalf("expected self-copy refusal for case-mismatched same dir, got: %v", err)
	}

	// 3. file.copy with conflict=replace on ~/CaseProj/Sub/a.txt into ~/caseproj/sub must return CodeExists
	// without trashing or disturbing the source file.
	_, err := makeCall(t, n, "file.copy", map[string]any{
		"paths":    []string{"~/CaseProj/Sub/a.txt"},
		"dir":      "~/caseproj/sub",
		"conflict": proto.UploadConflictReplace,
	})
	wantCode(t, err, proto.CodeExists)
	if got, rerr := os.ReadFile(filepath.Join(upperDir, "Sub", "a.txt")); rerr != nil || string(got) != "hello" {
		t.Fatalf("self-replace copy damaged source file: got=%q err=%v", string(got), rerr)
	}

	// 4. file.move must refuse moving ~/caseproj into ~/CaseProj/Sub (descendant with different casing).
	if _, err := editCall(t, n, "file.move", map[string]any{
		"paths": []string{"~/caseproj"},
		"dir":   "~/CaseProj/Sub",
	}); err == nil || !strings.Contains(err.Error(), "can't be moved into itself") {
		t.Fatalf("expected self-move refusal for case-mismatched descendant, got: %v", err)
	}

	// 5. file.move of ~/CaseProj/Sub/a.txt into ~/caseproj/sub (same directory with different casing)
	// must be treated as an already-there no-op for both default conflict and conflict=replace.
	if _, err := editCall(t, n, "file.move", map[string]any{
		"paths": []string{"~/CaseProj/Sub/a.txt"},
		"dir":   "~/caseproj/sub",
	}); err != nil {
		t.Fatalf("same-dir case-mismatched move (default conflict) failed: %v", err)
	}
	if _, err := editCall(t, n, "file.move", map[string]any{
		"paths":    []string{"~/CaseProj/Sub/a.txt"},
		"dir":      "~/caseproj/sub",
		"conflict": proto.UploadConflictReplace,
	}); err != nil {
		t.Fatalf("same-dir case-mismatched move (conflict=replace) failed: %v", err)
	}
	if got, rerr := os.ReadFile(filepath.Join(upperDir, "Sub", "a.txt")); rerr != nil || string(got) != "hello" {
		t.Fatalf("same-dir case-mismatched move damaged source file: got=%q err=%v", string(got), rerr)
	}
}

func TestDirIsSameOrSubdirAndSameDir(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "proj")
	sub := filepath.Join(proj, "sub", "deep")
	sibling := filepath.Join(base, "proj2")
	for _, d := range []string{sub, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	projInfo, err := os.Lstat(proj)
	if err != nil {
		t.Fatal(err)
	}

	if !dirIsSameOrSubdir(proj, proj, projInfo) {
		t.Fatal("expected dirIsSameOrSubdir to match exact directory")
	}
	if !dirIsSameOrSubdir(sub, proj, projInfo) {
		t.Fatal("expected dirIsSameOrSubdir to match nested descendant")
	}
	if dirIsSameOrSubdir(sibling, proj, projInfo) {
		t.Fatal("expected dirIsSameOrSubdir to reject prefix-sharing sibling directory")
	}
	if !isSameOrSubdir(`C:\Users\sub`, `C:\`, '\\') {
		t.Fatal("expected isSameOrSubdir to match Windows drive root")
	}
	if !sameRealDir(proj, proj) || sameRealDir(proj, sibling) {
		t.Fatal("sameRealDir failed basic directory equality check")
	}

	// Symlink alias exercises the os.SameFile path even on case-sensitive Linux filesystems.
	if runtime.GOOS != "windows" {
		alias := filepath.Join(base, "alias")
		if err := os.Symlink(proj, alias); err != nil {
			t.Fatal(err)
		}
		if !sameRealDir(proj, alias) {
			t.Fatal("expected sameRealDir to recognize symlinked directory alias via os.SameFile")
		}
		if !dirIsSameOrSubdir(filepath.Join(alias, "sub", "deep"), proj, projInfo) {
			t.Fatal("expected dirIsSameOrSubdir to recognize descendant reached via aliased ancestor")
		}
	}

	// Cross-directory hard-link copy with conflict=replace must remain allowed (only same-dir self-replace is blocked).
	if runtime.GOOS != "windows" {
		skipOnRecycleBin(t)
		n, home := writeNode(t)
		src := filepath.Join(home, "dirA", "shared.txt")
		dstDir := filepath.Join(home, "dirB")
		makeFile(t, src, "hardlink-body")
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(dstDir, "shared.txt")
		if err := os.Link(src, dst); err != nil {
			t.Fatal(err)
		}
		if _, err := makeCall(t, n, "file.copy", map[string]any{
			"paths":    []string{"~/dirA/shared.txt"},
			"dir":      "~/dirB",
			"conflict": proto.UploadConflictReplace,
		}); err != nil {
			t.Fatalf("cross-directory hard-link replace copy unexpectedly failed: %v", err)
		}
		if got, rerr := os.ReadFile(dst); rerr != nil || string(got) != "hardlink-body" {
			t.Fatalf("replaced hard-link destination mismatch: got=%q err=%v", string(got), rerr)
		}
		if got, rerr := os.ReadFile(src); rerr != nil || string(got) != "hardlink-body" {
			t.Fatalf("source hard-link damaged: got=%q err=%v", string(got), rerr)
		}
	}
}
