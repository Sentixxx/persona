package proto

import "time"

// Typed identifiers and closed sets for in-place message editing and read-only history branches (#18238).
type (
	// BranchID identifies one persisted or transcript-derived historical branch snapshot (for example "br_<hex>").
	BranchID string
	// BranchGroupID identifies all versions anchored at the same edit/rewind point (for example "bg_<hex>").
	BranchGroupID string
	// ItemID identifies a transcript item across active and historical branches (for example "<uuid>#0").
	ItemID string
	// LineUUID identifies one JSONL transcript record line in a Claude parentUuid tree.
	LineUUID string
	// FeedID identifies one assistant_feed row attributed to a conversation or historical branch.
	FeedID string
	// WithdrawID identifies a Track B withdrawable side-effect candidate (reserved in Track A).
	WithdrawID string
	// ActionID identifies a Track B optional side-effect action (reserved in Track A).
	ActionID string
)

// Rewind refusal codes added for boundary protection (#18238).
const (
	CodeRewindBeforeCompact  = "rewind_before_compact"
	CodeRewindRetiredSegment = "rewind_retired_segment"
)

// BranchKind classifies why a historical branch snapshot was recorded.
type BranchKind string

const (
	BranchKindEdit   BranchKind = "edit"
	BranchKindRewind BranchKind = "rewind"
)

// Valid reports whether k is one of the known branch kinds.
func (k BranchKind) Valid() bool {
	return k == BranchKindEdit || k == BranchKindRewind
}

// BranchSource identifies where a historical branch's items live.
type BranchSource string

const (
	BranchSourceHub  BranchSource = "hub"
	BranchSourceNode BranchSource = "node"
)

// Valid reports whether s is one of the known branch sources.
func (s BranchSource) Valid() bool {
	return s == BranchSourceHub || s == BranchSourceNode
}

// RewindReason classifies whether a rewind was triggered directly or as part of an in-place edit.
type RewindReason string

const (
	RewindReasonRewind RewindReason = "rewind"
	RewindReasonEdit   RewindReason = "edit"
)

// Valid reports whether r is a known rewind reason (empty defaults to rewind).
func (r RewindReason) Valid() bool {
	return r == "" || r == RewindReasonRewind || r == RewindReasonEdit
}

// BranchState is the persistence lifecycle of a conversation_branches row.
type BranchState string

const (
	BranchStatePending   BranchState = "pending"
	BranchStateCommitted BranchState = "committed"
)

// Valid reports whether s is a known branch state.
func (s BranchState) Valid() bool {
	return s == BranchStatePending || s == BranchStateCommitted
}

// BranchVersion is one selectable entry inside a BranchGroup version switcher ("‹ 1/2 ›").
type BranchVersion struct {
	BranchID     BranchID     `json:"branch_id,omitempty"`
	VersionIndex int          `json:"version_index"`
	Current      bool         `json:"current,omitempty"`
	ItemID       ItemID       `json:"item_id,omitempty"`
	Kind         BranchKind   `json:"kind,omitempty"`
	Preview      string       `json:"preview,omitempty"`
	ItemCount    int          `json:"item_count,omitempty"`
	CreatedAt    time.Time    `json:"created_at,omitzero"`
	Source       BranchSource `json:"source,omitempty"`
}

// BranchGroup is overlaid on an active user Item when prior edited/rewound versions exist at its anchor.
type BranchGroup struct {
	GroupID      BranchGroupID   `json:"group_id"`
	AnchorItemID ItemID          `json:"anchor_item_id"`
	CurrentIndex int             `json:"current_index"`
	Total        int             `json:"total"`
	Versions     []BranchVersion `json:"versions"`
}

// BranchSummary describes a detached rewound tail branch with no replacement message yet.
type BranchSummary struct {
	BranchID     BranchID      `json:"branch_id"`
	GroupID      BranchGroupID `json:"group_id"`
	AnchorItemID ItemID        `json:"anchor_item_id"`
	Kind         BranchKind    `json:"kind"`
	Preview      string        `json:"preview,omitempty"`
	ItemCount    int           `json:"item_count"`
	CreatedAt    time.Time     `json:"created_at,omitzero"`
	Source       BranchSource  `json:"source"`
}

// BranchRef locates an archived item returned by session.item fallback inside its read-only historical branch.
type BranchRef struct {
	BranchID     BranchID      `json:"branch_id"`
	GroupID      BranchGroupID `json:"group_id"`
	VersionIndex int           `json:"version_index"`
	Total        int           `json:"total"`
}

// BranchPoint summarizes one abandoned branch root discovered in a Claude JSONL parentUuid tree (session.branches RPC, #18238).
type BranchPoint struct {
	RootUUID       LineUUID  `json:"root_uuid"`
	AnchorUUID     LineUUID  `json:"anchor_uuid"`
	SupersededUUID LineUUID  `json:"superseded_uuid,omitempty"`
	ReplacedItemID ItemID    `json:"replaced_item_id"`
	Preview        string    `json:"preview,omitempty"`
	ItemCount      int       `json:"item_count"`
	Manual         bool      `json:"manual,omitempty"`
	CreatedAt      time.Time `json:"created_at,omitzero"`
}
