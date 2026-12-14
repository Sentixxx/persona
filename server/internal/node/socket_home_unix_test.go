//go:build unix

package node

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestStandaloneServeLeavesOuterHomeSocketsAlone(t *testing.T) {
	shortHome(t)
	const reply = "outer home\n"
	before := make(map[string]os.FileInfo)
	for _, path := range []string{nodeclient.SocketPath(), RuntimeSocketPath()} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_, _ = io.WriteString(c, reply)
				_ = c.Close()
			}
		}()
		before[path], err = os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
	}

	t.Run("standalone serve", func(t *testing.T) {
		shortHome(t)
		instance, err := New("test")
		if err != nil {
			t.Fatal(err)
		}
		reader, writer := io.Pipe()
		defer reader.Close()
		done := make(chan error, 1)
		go func() { done <- instance.serveStandalone(t.Context(), reader, io.Discard) }()
		_ = writer.Close()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, io.EOF) {
				t.Fatalf("Node.Serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Node.Serve did not exit")
		}
	})
	for path, file := range before {
		if after, err := os.Lstat(path); err != nil || !os.SameFile(file, after) {
			t.Errorf("outer socket %s changed: %v", path, err)
		}
		c, err := net.DialTimeout("unix", path, time.Second)
		if err != nil {
			t.Error(err)
			continue
		}
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		got, err := io.ReadAll(c)
		_ = c.Close()
		if err != nil || string(got) != reply {
			t.Errorf("outer socket %s replied %q, %v", path, got, err)
		}
	}
}
