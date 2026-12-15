package sharedelegation

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	HandoffTurnMost = 2000
	HumanSendsMost  = 64
	HumanSendsKeep  = 30 * time.Minute
)

// TurnToken binds one verified human turn message to the hub-minted
// share_delegation_turns token and the admitted owner identity.
type TurnToken struct {
	token        string
	issuer       string
	ownerSubject string
}

// NewTurnToken constructs an immutable TurnToken.
func NewTurnToken(token, issuer, ownerSubject string) TurnToken {
	return TurnToken{token: token, issuer: issuer, ownerSubject: ownerSubject}
}

func (t TurnToken) Token() string        { return t.token }
func (t TurnToken) Issuer() string       { return t.issuer }
func (t TurnToken) OwnerSubject() string { return t.ownerSubject }

type bookEntry struct {
	tok TurnToken
	at  time.Time
}

// Book tracks hub-vouched share delegation tokens in memory by (session, client_msg_id).
// Entries are write-once per message ID until explicitly cleared (on markReplyOnly or voidSend).
type Book struct {
	mu sync.Mutex
	m  map[string]map[string]bookEntry
}

func (b *Book) Set(session, id string, tok TurnToken) {
	if session == "" || id == "" || tok.token == "" || tok.issuer == "" || tok.ownerSubject == "" {
		return
	}
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[string]map[string]bookEntry{}
	}
	ids := b.m[session]
	if ids == nil {
		for k, other := range b.m {
			fresh := false
			for _, e := range other {
				if now.Sub(e.at) <= HumanSendsKeep {
					fresh = true
					break
				}
			}
			if !fresh {
				delete(b.m, k)
			}
		}
		ids = map[string]bookEntry{}
		b.m[session] = ids
	}
	for k, e := range ids {
		if now.Sub(e.at) > HumanSendsKeep {
			delete(ids, k)
		}
	}
	if _, exists := ids[id]; exists {
		return
	}
	if len(ids) >= HumanSendsMost {
		oldest, oldestAt := "", time.Time{}
		for k, e := range ids {
			if oldest == "" || e.at.Before(oldestAt) {
				oldest, oldestAt = k, e.at
			}
		}
		if oldest != "" {
			delete(ids, oldest)
		}
	}
	ids[id] = bookEntry{tok: tok, at: now}
}

func (b *Book) Clear(session, id string) {
	if session == "" || id == "" {
		return
	}
	b.mu.Lock()
	if ids := b.m[session]; ids != nil {
		delete(ids, id)
		if len(ids) == 0 {
			delete(b.m, session)
		}
	}
	b.mu.Unlock()
}

func (b *Book) HasSession(session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.m[session]) > 0
}

func (b *Book) Get(session, id string) (TurnToken, bool) {
	if session == "" || id == "" {
		return TurnToken{}, false
	}
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.m[session][id]
	if !ok || now.Sub(e.at) > HumanSendsKeep {
		return TurnToken{}, false
	}
	return e.tok, true
}

// TurnHost provides live conversation provenance checks without coupling this
// application package to the assistant root package.
type TurnHost interface {
	Unattended(ctx context.Context, machine, session string) bool
	UserOpened(ctx context.Context, session string) bool
	FetchLastTurnItems(ctx context.Context, machine, session string) ([]proto.Item, error)
	MatchHumanSend(session, clientMsgID, text string, picture bool, line string) (TurnToken, bool)
	MatchFirstHumanSend(session, text, line string) (TurnToken, bool)
	FirstReplySendID() string
}

// VerifiedTurn is the live-verified turn provenance eligible for Step 1
// pending-claim candidate attribution (never direct ownership).
type VerifiedTurn struct {
	request      devicewire.ShareDelegationRequest
	issuer       string
	ownerSubject string
}

func (v VerifiedTurn) Request() devicewire.ShareDelegationRequest { return v.request }
func (v VerifiedTurn) Issuer() string                             { return v.issuer }
func (v VerifiedTurn) OwnerSubject() string                       { return v.ownerSubject }

// VerifyTurn checks that the current turn of (convMachine, convSession) is a
// user-opened, non-unattended turn whose non-tool-result user messages are all
// hub-vouched inputs from a single enrolled owner. Any external item, scheduled
// prompt, mixed owner, or TOCTOU unattended transition fails closed.
func VerifyTurn(ctx context.Context, host TurnHost, convMachine, convSession string) (VerifiedTurn, bool) {
	if host == nil || convMachine == "" || convSession == "" {
		return VerifiedTurn{}, false
	}
	if host.Unattended(ctx, convMachine, convSession) {
		return VerifiedTurn{}, false
	}
	if !host.UserOpened(ctx, convSession) {
		return VerifiedTurn{}, false
	}
	items, err := host.FetchLastTurnItems(ctx, convMachine, convSession)
	if err != nil || len(items) == 0 || len(items) >= HandoffTurnMost {
		return VerifiedTurn{}, false
	}
	first := items[0]
	if first.Role != "user" || (first.Kind != proto.KindText && first.Kind != proto.KindImage) || first.Queued {
		return VerifiedTurn{}, false
	}
	var picked TurnToken
	var pickedID string
	matched := false
	for idx, it := range items {
		if it.Role != "user" || it.Kind == proto.KindToolResult || it.ToolUseID != "" {
			continue
		}
		if it.Queued || isExternalTurnItem(it) {
			return VerifiedTurn{}, false
		}
		line := HandoffLine(it.ID)
		var tok TurnToken
		var id string
		var ok bool
		switch it.Kind {
		case proto.KindImage:
			if it.ClientMsgID == "" {
				return VerifiedTurn{}, false
			}
			tok, ok = host.MatchHumanSend(convSession, it.ClientMsgID, "", true, line)
			id = it.ClientMsgID
		case proto.KindText:
			if it.ClientMsgID != "" {
				tok, ok = host.MatchHumanSend(convSession, it.ClientMsgID, it.Text, false, line)
				id = it.ClientMsgID
			} else if idx == 0 {
				tok, ok = host.MatchFirstHumanSend(convSession, it.Text, line)
				id = host.FirstReplySendID()
			}
		default:
			return VerifiedTurn{}, false
		}
		if !ok || tok.token == "" || tok.issuer == "" || tok.ownerSubject == "" || id == "" {
			return VerifiedTurn{}, false
		}
		if matched && (tok.issuer != picked.issuer || tok.ownerSubject != picked.ownerSubject) {
			return VerifiedTurn{}, false
		}
		if !matched {
			picked, pickedID, matched = tok, id, true
		}
	}
	if !matched {
		return VerifiedTurn{}, false
	}
	if host.Unattended(ctx, convMachine, convSession) {
		return VerifiedTurn{}, false
	}
	return VerifiedTurn{
		request: devicewire.ShareDelegationRequest{
			Kind:                devicewire.ShareDelegationTurnCandidate,
			Token:               picked.token,
			ConversationMachine: wireids.MachineID(convMachine),
			ConversationSession: wireids.SessionID(convSession),
			ClientMsgID:         wireids.ClientMsgID(pickedID),
		},
		issuer:       picked.issuer,
		ownerSubject: picked.ownerSubject,
	}, true
}

func isExternalTurnItem(it proto.Item) bool {
	if it.Source != nil || it.Injected != nil || it.From != "" || it.Task != nil || it.Wake {
		return true
	}
	if prompts.ItemSource(it) != nil {
		return true
	}
	if it.Kind == proto.KindText && it.Text != "" {
		if prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: it.Text}) != nil {
			return true
		}
	}
	return false
}

// HandoffLine returns the transcript line key before the last "#".
func HandoffLine(id string) string {
	if i := strings.LastIndexByte(id, '#'); i >= 0 {
		return id[:i]
	}
	return id
}

// TurnBinder binds a one-time conversation start proof to a hub turn token.
type TurnBinder interface {
	BindShareTurn(context.Context, assistantwire.ShareBindTurnParams) (assistantwire.ShareBindTurnResult, error)
}

// BindConversationTurn consumes a one-time start proof from ctx via binder and
// records the returned turn token in book under firstID.
func BindConversationTurn(ctx context.Context, binder TurnBinder, book *Book, machine, session, firstID string) assistantwire.ShareBindTurnResult {
	proof := assistantwire.ShareTurnStartProofOf(ctx)
	if proof == "" || binder == nil || book == nil || machine == "" || session == "" || firstID == "" {
		return assistantwire.ShareBindTurnResult{}
	}
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	res, err := binder.BindShareTurn(bctx, assistantwire.ShareBindTurnParams{
		Proof:               proof,
		ConversationMachine: wireids.MachineID(machine),
		ConversationSession: wireids.SessionID(session),
		ClientMsgID:         wireids.ClientMsgID(firstID),
	})
	if err == nil && res.Bound && res.Token != "" && res.Caller.OwnerSubject != "" {
		book.Set(session, firstID, NewTurnToken(res.Token, res.Caller.Issuer, res.Caller.OwnerSubject))
		return res
	}
	return assistantwire.ShareBindTurnResult{}
}
