package prompts

// RoutedCard describes the pending interaction and how its reviewer can answer it.
type RoutedCard struct {
	Language, Source, Kind        string
	InteractionID, Machine        string
	SessionID, Tool, Ask          string
	Supervisory, Answer, Approval bool
	ConfirmOutbound               bool
	Target                        OutboundCardTarget
	EscalatedBy                   string
	EscalationReason              string
	EscalationRecommend           string
	EscalationWhyOwner            string
}

// OutboundCardTarget carries only the target address and open to-do authorization facts.
type OutboundCardTarget struct {
	Machine, SessionID, TodoID                   string
	CallerOwnsOrSupervises, MainOwnsOrSupervises bool
}

func RenderRoutedCard(a RoutedCard) string { return render("assistant/routed_card", a) }
