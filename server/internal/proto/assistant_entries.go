package proto

import "time"

// AssistantEntrySource reserves message, card and repository pointers for later quote verification.
type AssistantEntrySource struct {
	Machine string `json:"machine"`
	Session string `json:"session"`
	Message string `json:"msg_uuid,omitempty"`
	Card    string `json:"card_id,omitempty"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	// UI names the extension whose app screen the owner wrote the entry on (a managed rulebook's owner write).
	UI string `json:"ui,omitempty"`
}

// RulebookTagPrefix is the tag every managed rulebook entry carries, "rulebook:<slug>", mirrored from Rule.Rulebook so
// the ledger's tag filter (and its jsonb index) finds a rulebook's entries.
const RulebookTagPrefix = "rulebook:"

// AssistantEntryRule is the structured part of a managed rulebook entry (type "rule"): which rulebook, its stable key,
// its group and how it is ordered and shown. The JSON names are the extensions' contract (assistant.schema.json).
type AssistantEntryRule struct {
	Rulebook       string `json:"rulebook"`
	Key            string `json:"key"`
	Group          string `json:"group"`
	Priority       int    `json:"priority,omitempty"`
	CompactText    string `json:"compact_text,omitempty"`
	ReviewBy       string `json:"review_by,omitempty"`
	UntilCondition string `json:"until_condition,omitempty"`
	SupersedeNote  string `json:"supersede_note,omitempty"`
	ProvenanceNote string `json:"provenance_note,omitempty"`
}

type AssistantEntryScope struct {
	Executor string   `json:"executor"`
	Machine  []string `json:"machine"`
	Project  []string `json:"project"`
	Personal bool     `json:"personal"`
}

// AssistantEntryDecision keeps unknown reversibility distinct from an explicit no.
type AssistantEntryDecision struct {
	Options    []string `json:"options"`
	Selected   []string `json:"selected"`
	Rejected   []string `json:"rejected"`
	Reason     string   `json:"reason"`
	Reversible *bool    `json:"reversible"`
}

type AssistantEntry struct {
	OriginSpace string                  `json:"origin_space"`
	Category    []string                `json:"category"`
	ID          string                  `json:"id"`
	Type        string                  `json:"type"`
	Text        string                  `json:"text"`
	Quote       string                  `json:"quote"`
	Source      AssistantEntrySource    `json:"source"`
	RelayedVia  []string                `json:"relayed_via"`
	Scope       AssistantEntryScope     `json:"scope"`
	At          time.Time               `json:"at"`
	ExpiresAt   *time.Time              `json:"expires_at"`
	Supersedes  string                  `json:"supersedes"`
	Trust       string                  `json:"trust"`
	Status      string                  `json:"status"`
	By          string                  `json:"by"`
	Tag         []string                `json:"tag"`
	Decision    *AssistantEntryDecision `json:"decision,omitempty"`
	Rule        *AssistantEntryRule     `json:"rule,omitempty"`
	// ExtID is the publishing extension's own id for the entry (a managed rulebook entry's stable reference).
	ExtID string `json:"ext_id,omitempty"`
}

// AssistantEntryScopeFilter matches all specified dimensions; empty machine/project constraints on
// an entry apply everywhere. Personal is a filter, never a permission grant.
type AssistantEntryScopeFilter struct {
	Executor string   `json:"executor,omitempty"`
	Machine  []string `json:"machine,omitempty"`
	Project  []string `json:"project,omitempty"`
	Personal *bool    `json:"personal,omitempty"`
}

type AssistantEntriesParams struct {
	After  string                     `json:"after,omitempty"`
	Limit  int                        `json:"limit,omitempty"`
	By     string                     `json:"by,omitempty"`
	Trust  string                     `json:"trust,omitempty"`
	Status string                     `json:"status,omitempty"`
	Scope  *AssistantEntryScopeFilter `json:"scope,omitempty"`
	Tag    string                     `json:"tag,omitempty"`
	Type   string                     `json:"type,omitempty"`
}

type AssistantEntriesResult struct {
	Entries []AssistantEntry `json:"entries"`
	After   string           `json:"after"`
	HasMore bool             `json:"has_more"`
}

// AssistantEntriesChanged is the public invalidation payload, without internal routing metadata.
type AssistantEntriesChanged struct {
	ID       string `json:"id"`
	RecordID string `json:"record_id"`
	Status   string `json:"status"`
	// Rulebook is the managed rulebook the changed entry belongs to; empty for any other entry.
	Rulebook string `json:"rulebook,omitempty"`
}
