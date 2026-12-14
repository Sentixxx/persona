package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/link"
)

// ResidentTransport owns the attach listener and its run lock independently of a connection's Node.
// Keeping duplicates through exec leaves the same socket and accept backlog available to reconnecting relays.
type ResidentTransport struct {
	Listener net.Listener
	sockets  *socketOwner
	reload   *ResidentReload
}

// SetReload attaches the resident's reload coordinator so standby mode can also serve bundle_update.* socket calls.
func (t *ResidentTransport) SetReload(reload *ResidentReload) {
	if t != nil {
		t.reload = reload
	}
}

type attachListener struct {
	*keptListenerView
	owner *socketOwner
}

func (ln *attachListener) Accept() (net.Conn, error) {
	for {
		ln.owner.mu.Lock()
		current := ln.owner.attach
		ln.owner.mu.Unlock()
		view := keptListenerView{k: current, done: ln.done}
		conn, err := view.Accept()
		if err == nil || ln.isClosed() {
			return conn, err
		}
		ln.owner.mu.Lock()
		changed := current != ln.owner.attach
		ln.owner.mu.Unlock()
		if !changed {
			return nil, err
		}
	}
}

func newResidentTransport(binding *socketBinding, lock *os.File) *ResidentTransport {
	o := &socketOwner{lockPath: binding.path + ".run", lock: lock, attach: &keptSocket{socketBinding: binding}}
	if SocketHandoverSupported {
		o.kept = make(map[string]*keptSocket)
	}
	return &ResidentTransport{Listener: &attachListener{o.attach.view(), o}, sockets: o}
}

func (o *socketOwner) repairAttachLocked(ctx context.Context, logf func(string, ...any)) (*socketBinding, error) {
	if o.closed {
		return nil, net.ErrClosed
	}
	old := o.attach
	path := old.path
	fi, err := socketEntry(path)
	if err != nil {
		return nil, err
	}
	if os.SameFile(fi, old.boundFileInfo) {
		return old.socketBinding, nil
	}
	if fi != nil {
		if err := probeSocket(ctx, path, nil); err != nil {
			return nil, err
		}
	}
	binding, err := bindSocket(ctx, path, fi, false)
	if err != nil {
		return nil, err
	}
	o.attach = &keptSocket{socketBinding: binding}
	old.close()
	binding.logRepair(logf)
	return binding, nil
}

func (o *socketOwner) watchAttach(ctx context.Context, logf func(string, ...any)) {
	tick := time.NewTicker(o.checkInterval())
	defer tick.Stop()
	var lastErr string
	for {
		o.mu.Lock()
		_, err := o.repairAttachLocked(ctx, logf)
		path := o.attach.path
		o.mu.Unlock()
		if err == nil {
			lastErr = ""
		} else if ctx.Err() == nil && err.Error() != lastErr {
			lastErr = err.Error()
			logf("check socket %s: %v", path, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func OpenResidentTransport(ctx context.Context) (*ResidentTransport, error) {
	path := AttachSocketPath()
	if transport, inherited, err := inheritedResidentTransport(path); inherited || err != nil {
		return transport, err
	}
	lock, err := lockSocketRun(ctx, path+".run", socketLockWait)
	if errors.Is(err, link.ErrLocked) {
		return nil, fmt.Errorf("a resident node is already running (%s.run is locked)", path)
	}
	if err != nil {
		return nil, fmt.Errorf("resident node lock: %w", err)
	}
	if err := prepareResidentSocketDirs(filepath.Dir(path)); err != nil {
		_ = lock.Close()
		return nil, err
	}
	// The transport does not exist yet. This owner holds the run lock while
	// inspecting and binding attach, and while cleaning up the legacy Windows path.
	initial := &socketOwner{lock: lock}
	view, err := initial.listenLocked(ctx, path, false, nil, nil, nil)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	sweepLegacyResidentSocket(ctx)
	return newResidentTransport(view.socketBinding, lock), nil
}

func (t *ResidentTransport) Close() { t.close(nil) }

func (t *ResidentTransport) close(sweep func()) {
	o := t.sockets
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return
	}
	o.closed = true
	_ = t.Listener.Close()
	o.attach.close()
	for _, k := range o.kept {
		k.close()
	}
	if sweep != nil {
		sweep()
	}
	_ = o.lock.Close()
}
