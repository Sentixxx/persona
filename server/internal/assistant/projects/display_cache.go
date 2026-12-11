package projects

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/maphash"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// displayProjectsMaxAge bounds how long the session tree display reuses project memberships whose inputs look
// unchanged: a safety net for inputs the key does not cover (machine aliases resolved by the host, and session
// aliases read from the decorated list or a node when a handle is not in the graph).
const displayProjectsMaxAge = 30 * time.Second

var displayProjectsNow = time.Now

var displayProjectsSeed = maphash.MakeSeed()

// displayProjectsStore is the store whose fingerprint and records key the display cache; tests replace it.
var displayProjectsStore = func(c *Component) ProjectStore { return c.projectStore() }

// displayProjectsCache keeps the last project memberships computed for a display read and the key of their inputs.
// The memberships map is shared with readers and never changed after it is stored.
type displayProjectsCache struct {
	mu          sync.Mutex
	key         uint64
	at          time.Time
	memberships map[sessiontree.NodeKey]proto.SessionTreeProject
}

// displaySessionTreeProjects is sessionTreeProjectsOf over the whole graph and live list for a display read
// (nodegraph.DisplayRead), reused while its inputs are unchanged: the graph listing as listed (tree rows included),
// the live rows apart from fields that change on every push, the project records, and the store's fingerprint of
// the filing, removal, To-do link, To-do and tree tables. A store without that fingerprint is never cached.
func (c *Component) displaySessionTreeProjects(ctx context.Context, live []proto.Session) (map[sessiontree.NodeKey]proto.SessionTreeProject, error) {
	// The live list comes from a map: give it one order for both the key and the projection, so equal rows key
	// equal and the cached result is one the same input could have produced.
	live = slices.Clone(live)
	slices.SortStableFunc(live, func(a, b proto.Session) int {
		return cmp.Or(cmp.Compare(a.MachineID, b.MachineID), cmp.Compare(a.SessionID, b.SessionID))
	})
	g := c.host.Graph()
	store := displayProjectsStore(c)
	// The fingerprint is read before the data the memberships are computed from: a write in between is computed
	// under the older key and recomputed on the next read, never kept under the newer one.
	var dbVersion string
	versioned, cacheable := store.(interface {
		DisplayVersion(context.Context) (string, error)
	})
	if cacheable {
		var err error
		if dbVersion, err = versioned.DisplayVersion(ctx); err != nil {
			cacheable = false
		}
	}
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, err
	}
	var key uint64
	if cacheable {
		records, err := store.ListProjects(ctx)
		if err != nil {
			cacheable = false
		} else {
			key = displayProjectsKey(gnodes, live, records, dbVersion)
		}
	}
	now := displayProjectsNow()
	cache := &c.displayProjects
	if cacheable {
		cache.mu.Lock()
		if cache.memberships != nil && cache.key == key && now.Sub(cache.at) < displayProjectsMaxAge && !now.Before(cache.at) {
			m := cache.memberships
			cache.mu.Unlock()
			return m, nil
		}
		cache.mu.Unlock()
	}
	memberships := c.sessionTreeProjectsOf(ctx, graphTreeListingOf(g, gnodes, true), true, live)
	// A write during the computation may have been read: keep the result only if the tables did not move.
	if cacheable {
		after, err := versioned.DisplayVersion(ctx)
		cacheable = err == nil && after == dbVersion
	}
	if cacheable && memberships != nil {
		cache.mu.Lock()
		cache.key, cache.at, cache.memberships = key, now, memberships
		cache.mu.Unlock()
	}
	return memberships, nil
}

func displayProjectsKey(gnodes []nodegraphwire.Node, live []proto.Session, records []assistantwire.ProjectRecord, dbVersion string) uint64 {
	var h maphash.Hash
	h.SetSeed(displayProjectsSeed)
	var num [8]byte
	writeString := func(s string) {
		binary.LittleEndian.PutUint64(num[:], uint64(len(s)))
		h.Write(num[:])
		h.WriteString(s)
	}
	writeUint := func(v uint64) {
		binary.LittleEndian.PutUint64(num[:], v)
		h.Write(num[:])
	}
	writeUint(uint64(len(gnodes)))
	for _, n := range gnodes {
		writeString(n.ID.String())
		writeString(string(n.Kind))
		writeString(string(n.State))
		writeUint(uint64(n.Revision))
		labels := make([]string, 0, len(n.Labels))
		for k := range n.Labels {
			labels = append(labels, k)
		}
		slices.Sort(labels)
		writeUint(uint64(len(labels)))
		for _, k := range labels {
			writeString(k)
			writeString(n.Labels[k])
		}
		writeString(string(n.Meta))
	}
	writeUint(uint64(len(live)))
	for _, row := range live {
		writeString(row.MachineID)
		writeString(row.SessionID)
		writeUint(projectSessionSignature(row))
		// The signature drops LastText, but whether a row has any picks between rows that name the same session.
		if row.LastText != "" {
			writeUint(1)
		} else {
			writeUint(0)
		}
	}
	raw, _ := json.Marshal(records)
	writeString(string(raw))
	writeString(dbVersion)
	return h.Sum64()
}
