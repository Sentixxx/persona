package hub

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The calls between two paired hubs (docs/server/mesh.md "Mesh links"). Both ends of a link are hubs that run this
// package, so the descriptors are the hub's own (depguard.HubOwn), not a contract another program links.
const (
	peerMethodHello  = "hello"
	peerMethodUnpair = "unpair"
	peerMethodStream = "stream.open"
	peerMethodRelay  = "relay"
)

var (
	peerHelloMethod  = buswire.Method[peerHello, peerHello]{Name: peerMethodHello}
	peerUnpairMethod = buswire.Method[buswire.None, buswire.None]{Name: peerMethodUnpair}
	peerStreamMethod = buswire.Method[peerStreamOpen, buswire.None]{Name: peerMethodStream}
	// relay carries a call for another hub of the group; its reply is whatever that call answers, passed on as it is.
	peerRelayMethod = buswire.Method[meshRelayReq, json.RawMessage]{Name: peerMethodRelay}
)

// peerHello is the first call each way on a link: the hub's id, its name, its version and its mesh epoch.
type peerHello struct {
	HubID   wireids.HubID `json:"hub_id"`
	Name    string        `json:"name"`
	Version string        `json:"version,omitempty"`
	Epoch   int64         `json:"epoch"`
}

// peerStreamOpen asks the other hub to accept a new stream on the link.
type peerStreamOpen struct {
	ID string `json:"id"` // the stream on the link's multiplexer: the opening side's letter, a counter, a random suffix
}
