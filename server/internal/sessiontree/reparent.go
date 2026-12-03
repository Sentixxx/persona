package sessiontree

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ReparentSubtree plans the whole move before either store writes it. The parent
// and each moved ancestor can only narrow a descendant's existing policy.
func ReparentSubtree(nodes []proto.SessionTreeNode, key NodeKey, parent *proto.SessionTreeNode, now time.Time) ([]proto.SessionTreeNode, error) {
	keys, err := CollectSubtreeKeys(nodes, key)
	if err != nil {
		return nil, err
	}
	byKey := make(map[NodeKey]proto.SessionTreeNode, len(nodes))
	for _, n := range nodes {
		byKey[KeyOf(n)] = n
	}
	newRoot, depth := key, 0
	if parent != nil {
		if KeyOf(*parent) == key {
			return nil, ErrCycleDetected
		}
		for _, k := range keys {
			if k == KeyOf(*parent) {
				return nil, ErrCycleDetected
			}
		}
		newRoot = NodeKey{MachineID: parent.RootMachineID, SessionID: parent.RootSessionID}
		depth = parent.Depth + 1
	}
	delta := depth - byKey[key].Depth
	updated := make([]proto.SessionTreeNode, 0, len(keys))
	for _, k := range keys {
		n := byKey[k]
		var ceiling *proto.SessionTreeNode
		if k == key {
			n.ParentMachineID, n.ParentSessionID = "", ""
			if parent != nil {
				ceiling = parent
				n.ParentMachineID, n.ParentSessionID = parent.MachineID, parent.SessionID
			}
		} else {
			p := byKey[NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID}]
			ceiling = &p
		}
		n.Depth += delta
		if n.Depth > HardMaxDepth || ceiling != nil && !n.Observed && n.Depth > ceiling.Policy.MaxDepth {
			return nil, fmt.Errorf("%w: reparent depth %d", ErrMaxDepthExceeded, n.Depth)
		}
		if ceiling != nil {
			n.Policy.MaxDepth = min(n.Policy.MaxDepth, ceiling.Policy.MaxDepth)
			n.Policy.MaxActiveChildren = min(n.Policy.MaxActiveChildren, ceiling.Policy.MaxActiveChildren)
			n.Policy.MaxTreeActive = min(n.Policy.MaxTreeActive, ceiling.Policy.MaxTreeActive)
			n.Policy.AllowWrite = n.Policy.AllowWrite && ceiling.Policy.AllowWrite
			n.Policy.AllowOutbound = n.Policy.AllowOutbound && ceiling.Policy.AllowOutbound
		}
		n.RootMachineID, n.RootSessionID = newRoot.MachineID, newRoot.SessionID
		n.UpdatedAt = now.UTC()
		byKey[k] = n
		updated = append(updated, n)
	}
	return updated, nil
}

// ReparentKeys returns the trimmed source and destination, with a zero
// destination for a detach.
func ReparentKeys(req proto.SessionTreeReparentRequest) (NodeKey, NodeKey, error) {
	source := NodeKey{MachineID: strings.TrimSpace(req.MachineID), SessionID: strings.TrimSpace(req.SessionID)}
	parent := NodeKey{MachineID: strings.TrimSpace(req.NewParentMachineID), SessionID: strings.TrimSpace(req.NewParentSessionID)}
	if source.MachineID == "" || source.SessionID == "" || (parent.MachineID == "") != (parent.SessionID == "") {
		return NodeKey{}, NodeKey{}, ErrInvalidRef
	}
	return source, parent, nil
}
