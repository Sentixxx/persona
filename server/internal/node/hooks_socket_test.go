package node

import (
	"context"
	"net"
)

func (n *Node) listenOnce(ctx context.Context) (net.Listener, error) {
	owner := n.socketOwner
	if owner == nil {
		owner = &socketOwner{lockPath: AttachSocketPath() + ".run"}
	}
	w := n.hookSocket(ctx, owner)
	if err := w.check(socketLockWait); err != nil {
		return nil, err
	}
	view := w.view
	context.AfterFunc(ctx, func() { _ = view.Close() })
	n.serveHookSocket(ctx, w, view)
	return view.Listener, nil
}
