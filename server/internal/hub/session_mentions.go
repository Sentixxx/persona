package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (h *Hub) admitSessionMentions(ctx context.Context, machine, session, messageID string, indirect bool) error {
	submission, verified := ctx.Value(trustedSubmissionKey{}).(devicewire.Submission)
	if !verified || indirect || len(prompts.SessionMentions(submission.OriginalText)) == 0 {
		return nil
	}
	admission := assistantwire.SessionMentionSubmission{
		SessionRef: assistantwire.SessionRef{MachineID: machine, SessionID: session},
		MessageID:  wireids.ClientMsgID(cmp.Or(messageID, submission.ID)),
		Text:       submission.OriginalText,
	}
	err := h.asstOf(h.sessionOwner(machine, session)).call(ctx, assistantwire.MethodSessionMentionSubmission, admission, nil)
	if rpcCodeOf(err) == bus.CodeUnknownMethod {
		return nil
	}
	return err
}

// An admitted start already succeeded. A grant write error must not cause a second start on retry.
func (h *Hub) recordFirstPromptMentions(ctx context.Context, machine, session, messageID string) {
	if machine == "" || session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := h.admitSessionMentions(ctx, machine, session, messageID, false); err != nil {
		h.logf("startSession: record first prompt mentions: %v", err)
	}
}

func (h *Hub) captureAssistantStartMentions(r *http.Request, body []byte) *http.Request {
	var in struct {
		Prompt string `json:"prompt"`
		Via    any    `json:"via"`
	}
	if json.Unmarshal(body, &in) != nil || viaMarked(in.Via) || len(prompts.SessionMentions(in.Prompt)) == 0 {
		return nil
	}
	r = h.captureHumanSubmission(r, in.Prompt)
	if _, verified := r.Context().Value(trustedSubmissionKey{}).(devicewire.Submission); !verified {
		return nil
	}
	return r
}
