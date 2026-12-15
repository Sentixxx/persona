package devicewire

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Caller is installed only by the authenticated hub transport. A display name,
// native transcript role, or client-supplied header never establishes ownership.
// SingleOwnerSelfClaim is set exclusively by a primary hub after verifying that
// the hub currently has exactly one owner_subject matching OwnerSubject (and
// holding the owner_subjects SHARE fence on POST /ownership-claim).
type Caller struct {
	Kind                 string  `json:"kind"`
	Issuer               string  `json:"issuer,omitempty"`
	CredentialID         string  `json:"credential_id,omitempty"`
	OwnerSubject         string  `json:"owner_subject,omitempty"`
	BindingRevision      int64   `json:"binding_revision,omitempty"`
	AdmissionID          string  `json:"admission_id,omitempty"`
	SingleOwnerSelfClaim bool    `json:"single_owner_self_claim,omitempty"`
	ShareOrigin          *string `json:"share_origin,omitempty"`
}
type Submission struct {
	ID           string `json:"submission_id"`
	Kind         string `json:"kind"`
	OriginalText string `json:"original_text"`
}

// SubmissionApprovalClarification is created only by the hub after consuming a
// one-time proof bound to an authenticated question on a prepared approval.
const SubmissionApprovalClarification = "approval_clarification"

type ShareAuthority struct {
	Issuer     string `json:"issuing_authority"`
	Machine    string `json:"machine_reference"`
	Generation string `json:"assignment_generation"`
}

// OwnerSubjectID identifies a trusted sharing owner subject enrolled on the hub.
type OwnerSubjectID string

// Valid reports whether id is a non-empty owner subject ID.
func (id OwnerSubjectID) Valid() bool { return id != "" }

// ManagerShareID identifies a registered manager on the hub bus for assistant sharing.
type ManagerShareID string

// Valid reports whether id is a non-empty manager ID.
func (id ManagerShareID) Valid() bool { return id != "" }

// AssistantShareAuthority carries the hub's live manager-to-owner binding proof
// over the bus (never in HTTP headers or public JSON).
type AssistantShareAuthority struct {
	Issuer          wireids.HubID  `json:"issuing_authority"`
	Manager         ManagerShareID `json:"manager_id"`
	OwnerSubject    OwnerSubjectID `json:"owner_subject"`
	BindingRevision int64          `json:"binding_revision"`
}

type callerContextKey struct{}
type shareAuthorityKey struct{}
type assistantShareAuthorityKey struct{}

var VerifyAssistantBindingMethod = buswire.Method[AssistantShareAuthority, bool]{Name: "sharing.verify_assistant_binding"}

type ownerAnswerKey struct{}

// WithOwnerAnswer carries a card answer's provenance from the authenticated hub bus to Devices.
func WithOwnerAnswer(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerAnswerKey{}, true)
}

func IsOwnerAnswer(ctx context.Context) bool {
	ok, _ := ctx.Value(ownerAnswerKey{}).(bool)
	return ok
}

// WithoutOwnerAnswer prevents a delegated answer or derived message from
// inheriting the authenticated owner's card provenance.
func WithoutOwnerAnswer(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerAnswerKey{}, false)
}

func WithShareAuthority(ctx context.Context, a ShareAuthority) context.Context {
	return context.WithValue(ctx, shareAuthorityKey{}, a)
}
func ShareAuthorityOf(ctx context.Context) ShareAuthority {
	a, _ := ctx.Value(shareAuthorityKey{}).(ShareAuthority)
	return a
}

// ShareAuthorityReporter keeps private authority outside JSON and HTTP headers.
type ShareAuthorityReporter interface{ SetShareAuthority(ShareAuthority) }

// WithAssistantShareAuthority attaches live hub-verified manager-to-owner binding
// authority for assistant sharing to ctx.
func WithAssistantShareAuthority(ctx context.Context, a AssistantShareAuthority) context.Context {
	return context.WithValue(ctx, assistantShareAuthorityKey{}, a)
}

// AssistantShareAuthorityOf reads hub-verified assistant sharing authority from ctx.
func AssistantShareAuthorityOf(ctx context.Context) AssistantShareAuthority {
	a, _ := ctx.Value(assistantShareAuthorityKey{}).(AssistantShareAuthority)
	return a
}

// AssistantShareAuthorityReporter keeps assistant sharing authority outside JSON and HTTP headers.
type AssistantShareAuthorityReporter interface {
	SetAssistantShareAuthority(AssistantShareAuthority)
}

func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerContextKey{}, c)
}
func CallerOf(ctx context.Context) Caller { c, _ := ctx.Value(callerContextKey{}).(Caller); return c }

// ShareRoutes belong to the devices manager, not the hub's business storage.
var ShareRoutes = []string{
	"GET /api/v1/sessions/{mid}/{sid}/share-catalog",
	"POST /api/v1/sessions/{mid}/{sid}/share-preview",
	"GET /api/v1/sessions/{mid}/{sid}/share-preview/{preview_id}",
	"GET /api/v1/sessions/{mid}/{sid}/ownership-claim",
	"POST /api/v1/sessions/{mid}/{sid}/ownership-claim",
	"POST /api/v1/agent-shares",
	"GET /api/v1/agent-shares",
	"GET /api/v1/agent-shares/{share_id}",
	"GET /api/v1/agent-shares/{share_id}/messages",
	"PATCH /api/v1/agent-shares/{share_id}",
	"POST /api/v1/agent-shares/{share_id}/link",
	"DELETE /api/v1/agent-shares/{share_id}",
	"GET /api/v1/assistant-shares/conversations/{mid}/{sid}/share-catalog",
	"POST /api/v1/assistant-shares/conversations/{mid}/{sid}/share-preview",
	"GET /api/v1/assistant-shares/conversations/{mid}/{sid}/share-preview/{preview_id}",
	"POST /api/v1/assistant-shares",
	"GET /api/v1/assistant-shares",
	"GET /api/v1/assistant-shares/{share_id}",
	"GET /api/v1/assistant-shares/{share_id}/messages",
	"PATCH /api/v1/assistant-shares/{share_id}",
	"POST /api/v1/assistant-shares/{share_id}/link",
	"DELETE /api/v1/assistant-shares/{share_id}",
}

func IsShareLinkRequest(method, path string) bool {
	return method == "POST" && strings.HasSuffix(path, "/link") &&
		(strings.HasPrefix(path, "/api/v1/agent-shares/") || strings.HasPrefix(path, "/api/v1/assistant-shares/"))
}

const SharingCapability = "agent_sharing.v1"
const ProjectionMethod = "session.share_projection"
const ProjectionCapability = "share_projection.v1"
const AgyProjectionCapability = "share_projection_agy.v1"
const CreationCapability = "creation_receipt.v1"
const TodoCreationCapability = "todo_creation_id.v1"

type ShareDelegationKind string

const ShareDelegationTurnCandidate ShareDelegationKind = "turn_candidate"

// Valid reports whether k is a defined ShareDelegationKind value.
func (k ShareDelegationKind) Valid() bool {
	return k == ShareDelegationTurnCandidate
}

// ShareCreationMode instructs the devices manager whether a verified new
// session start writes a direct ownership intent or a pending-claim intent.
type ShareCreationMode string

const (
	ShareCreationDirect    ShareCreationMode = "direct"
	ShareCreationCandidate ShareCreationMode = "candidate"
)

// Valid reports whether m is a defined ShareCreationMode value.
func (m ShareCreationMode) Valid() bool {
	return m == ShareCreationDirect || m == ShareCreationCandidate
}

// ShareDelegationRequest carries a hub-issued delegation token on an internal
// delegated session start so the center hub can live-verify ownership eligibility.
type ShareDelegationRequest struct {
	Kind                ShareDelegationKind `json:"kind"`
	Token               string              `json:"token"`
	ConversationMachine wireids.MachineID   `json:"conversation_machine_id,omitempty"`
	ConversationSession wireids.SessionID   `json:"conversation_session_id,omitempty"`
	ClientMsgID         wireids.ClientMsgID `json:"client_msg_id,omitempty"`
}

const MethodShareVerifyDelegation = "sharing.verify_delegation"

// ShareVerifyDelegationParams asks the center hub to verify a delegation token
// for a newly created session on MachineID.
type ShareVerifyDelegationParams struct {
	MachineID  wireids.MachineID      `json:"machine_id"`
	Delegation ShareDelegationRequest `json:"delegation"`
}

// ShareVerifyDelegationResult is the center hub's live verification verdict.
type ShareVerifyDelegationResult struct {
	Verified  bool              `json:"verified"`
	Caller    Caller            `json:"caller,omitempty"`
	Authority ShareAuthority    `json:"share_authority,omitempty"`
	Mode      ShareCreationMode `json:"share_mode,omitempty"`
}

var ShareVerifyDelegationMethod = buswire.Method[ShareVerifyDelegationParams, ShareVerifyDelegationResult]{Name: MethodShareVerifyDelegation}

type shareDelegationKey struct{}

// WithShareDelegation attaches an internal delegated sharing request to ctx.
func WithShareDelegation(ctx context.Context, req ShareDelegationRequest) context.Context {
	return context.WithValue(ctx, shareDelegationKey{}, req)
}

// ShareDelegationOf reads an internal delegated sharing request from ctx.
func ShareDelegationOf(ctx context.Context) (ShareDelegationRequest, bool) {
	req, ok := ctx.Value(shareDelegationKey{}).(ShareDelegationRequest)
	return req, ok
}

type ShareSelection struct {
	Mode          string   `json:"mode"`
	FromMessageID string   `json:"from_message_id,omitempty"`
	MessageIDs    []string `json:"message_ids,omitempty"`
}
type ShareExecution struct {
	Kind      string        `json:"kind"`
	Text      string        `json:"text,omitempty"`
	ToolID    string        `json:"tool_id,omitempty"`
	Name      string        `json:"name,omitempty"`
	Arguments string        `json:"arguments,omitempty"`
	Results   []ShareResult `json:"results,omitempty"`
}
type ShareResult struct {
	Text string `json:"text"`
}

// MarshalJSON keeps the public share wire contract stable: a tool execution
// always carries a "results" array, including when the call has no result yet
// (a session shared while the tool was still running, an interrupted turn, or a
// result that never arrived). Older strict viewers rejected a tool without a
// results array and replaced the whole page with their error state; current
// viewers also tolerate the omitted field. Encoding the array explicitly keeps
// every producer on one shape, and an empty list means "no result yet". Text
// and agent steps keep the struct's omitempty shape.
func (e ShareExecution) MarshalJSON() ([]byte, error) {
	type shareExecutionAlias ShareExecution
	if e.Kind == "tool" {
		results := e.Results
		if results == nil {
			results = []ShareResult{}
		}
		return json.Marshal(struct {
			shareExecutionAlias
			Results []ShareResult `json:"results"`
		}{
			shareExecutionAlias: shareExecutionAlias(e),
			Results:             results,
		})
	}
	return json.Marshal(shareExecutionAlias(e))
}

// PublicShareMessageID identifies one message inside a share. Snapshots and
// ingestion mint it at random; publishing re-hashes it per share namespace, so
// the same message never keeps one ID across shares. The zero value marks a
// projected message whose public ID has not been assigned yet.
type PublicShareMessageID string

// Valid reports whether id is an assigned public message ID (non-empty).
func (id PublicShareMessageID) Valid() bool { return id != "" }

// PublicShareRole is the author of a PublicShareMessage: the user or the
// assistant. Public pages render exactly these two values.
type PublicShareRole string

const (
	PublicShareRoleUser      PublicShareRole = "user"
	PublicShareRoleAssistant PublicShareRole = "assistant"
)

// Valid reports whether r is a defined PublicShareRole value.
func (r PublicShareRole) Valid() bool {
	return r == PublicShareRoleUser || r == PublicShareRoleAssistant
}

type PublicShareMessage struct {
	ID        PublicShareMessageID `json:"message_id"`
	Role      PublicShareRole      `json:"role"`
	Text      string               `json:"text"`
	Execution []ShareExecution     `json:"execution,omitempty"`
}

// Frontier captures physical EOF separately from the last complete record. A row
// already partially present at enable time remains pre-existing when completed.
type ShareFrontier struct {
	Incarnation        string           `json:"incarnation"`
	Adapter            string           `json:"adapter"`
	Source             string           `json:"source_identity"`
	Branch             string           `json:"branch"`
	Boundary           int64            `json:"complete_record_boundary"`
	EOF                int64            `json:"observed_eof"`
	PrefixHash         string           `json:"accepted_prefix_sha256"`
	PartialHash        string           `json:"partial_prefix_sha256"`
	SubmissionSequence int64            `json:"submission_sequence"`
	FirstSeen          map[string]int64 `json:"first_seen"`
}

type ShareCreationID string

func (id ShareCreationID) Valid() bool { return id != "" }

type ShareProjectionRequest struct {
	BindPane        bool            `json:"bind_pane,omitempty"`
	ClaimCreationID ShareCreationID `json:"claim_creation_id,omitempty"`
	AgyConversation string          `json:"agy_conversation,omitempty"`
	Inspect         bool            `json:"inspect,omitempty"`
	SessionID       string          `json:"session_id"`
	Incarnation     string          `json:"incarnation"`
	Previous        *ShareFrontier  `json:"previous,omitempty"`
}
type ShareProjectionMessage struct {
	Submission bool   `json:"submission,omitempty"`
	Identity   string `json:"identity"`
	FirstSeen  int64  `json:"first_seen"`
	// Timestamp orders trusted submitted input alongside native replies; it is
	// never included in PublicShareMessage and never establishes eligibility.
	Timestamp time.Time          `json:"timestamp,omitempty"`
	Message   PublicShareMessage `json:"message"`
}
type ShareProjection struct {
	ReceiptVerified bool                     `json:"receipt_verified,omitempty"`
	AgyConversation string                   `json:"agy_conversation,omitempty"`
	Complete        bool                     `json:"complete"`
	Reason          string                   `json:"reason,omitempty"`
	Frontier        ShareFrontier            `json:"frontier"`
	Messages        []ShareProjectionMessage `json:"messages"`
	Omitted         int                      `json:"omitted_messages"`
	Omissions       []string                 `json:"omissions"`
	OmissionCounts  map[string]int           `json:"omission_counts,omitempty"`
}

type modeActorKey struct{}

// WithModeActor carries display-only provenance from a trusted bus request.
func WithModeActor(ctx context.Context, a *Actor) context.Context {
	return context.WithValue(ctx, modeActorKey{}, a)
}

func ModeActorOf(ctx context.Context) *Actor {
	a, _ := ctx.Value(modeActorKey{}).(*Actor)
	return a
}

// AssistantModeActor identifies an internal assistant request in existing timeline clients.
func AssistantModeActor() *Actor { return &Actor{Kind: "assistant", DeviceName: "Persona"} }
