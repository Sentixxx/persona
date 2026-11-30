package kb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// DiskUse adds up the sizes of the data directory's files, the search index apart; links and what is not a file are
// not counted, and a data directory that is not there yet holds nothing.
func TestDiskUse(t *testing.T) {
	dir := t.TempDir()
	write := func(rel string, size int) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("chats/lark-a/meta.json", 100)
	write("chats/lark-a/messages/2026-11-29.md", 2000)
	write("projects/app/summary.md", 300)
	write("docs/d1.json", 40)
	write(SearchIndexDir+"/manifest.json", 50)
	write(SearchIndexDir+"/seg-000001-00ff.idx", 7000)
	write(".searchless/x", 5) // a sibling whose name starts like the index's is not the index
	outside := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(outside, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "docs", "link.json")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	s := &Store{Dir: dir}
	files, index, err := s.DiskUse(context.Background())
	if err != nil || files != 100+2000+300+40+5 || index != 50+7000 {
		t.Fatalf("files %d index %d, %v", files, index, err)
	}

	if files, index, err := (&Store{Dir: filepath.Join(dir, "not-yet")}).DiskUse(context.Background()); err != nil || files != 0 || index != 0 {
		t.Fatalf("no directory: %d %d %v", files, index, err)
	}

	// A walk told to stop stops with its context's error, and says no size.
	for i := range diskUseCheckEvery {
		write("chats/many/messages/"+strconv.Itoa(i)+".md", 1)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if files, index, err := s.DiskUse(ctx); !errors.Is(err, context.Canceled) || files != 0 || index != 0 {
		t.Fatalf("cancelled: %d %d %v", files, index, err)
	}
}

// SearchIndexUpdated is the manifest's time: zero with no index.
func TestSearchIndexUpdated(t *testing.T) {
	dir := t.TempDir()
	s := &Store{Dir: dir}
	if at := s.SearchIndexUpdated(); !at.IsZero() {
		t.Fatalf("no index: %v", at)
	}
	if err := os.MkdirAll(s.searchDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(s.searchDir(), indexManifest)
	if err := os.WriteFile(manifest, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 11, 29, 21, 4, 5, 0, time.UTC)
	if err := os.Chtimes(manifest, when, when); err != nil {
		t.Fatal(err)
	}
	if at := s.SearchIndexUpdated(); !at.Equal(when) {
		t.Fatalf("updated %v, want %v", at, when)
	}
}
