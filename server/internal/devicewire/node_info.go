package devicewire

import (
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// NodeInfoMethod reads the current node identity, capabilities and Runner inventory.
var NodeInfoMethod = buswire.Method[nodeproto.NodeInfoQuery, proto.NodeInfo]{Name: MethodNodeInfo}

const MethodNodeInfo = "node.info"
