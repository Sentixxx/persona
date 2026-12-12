package assistant

import "github.com/nwverse/persona/server/internal/proto"

// directUserInteraction is the main conversation's card rule. Agent plans,
// ordinary permissions and terminal dialogs belong to the supervisor.
func directUserInteraction(ix proto.Interaction) bool {
	if ix.Delegating || !ix.NeedsAnswer() {
		return false
	}
	switch ix.Kind {
	case proto.IxQuestion, proto.IxElicitation:
		return true
	case proto.IxPermission:
		return ix.OwnerProposal || ix.Detachable || ix.DecisionClass.Valid() || ix.OutwardWrite || secretOrForm(ix)
	default:
		return false
	}
}
