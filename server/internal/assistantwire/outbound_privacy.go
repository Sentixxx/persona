package assistantwire

import "github.com/nwverse/persona/server/internal/buswire"

// OutboundPrivacyMethod checks external connector content before automatic approval.
const MethodOutboundPrivacy = "outbound.privacy"

var OutboundPrivacyMethod = buswire.Method[OutboundPrivacyParams, OutboundPrivacyResult]{Name: MethodOutboundPrivacy}

type OutboundPrivacyParams struct {
	Text string `json:"text"`
}

type OutboundPrivacyResult struct {
	Clear bool `json:"clear"`
}
