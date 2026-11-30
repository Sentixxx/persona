package lark

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// agentDigestWindow is how long normal background-Agent completions share one digest window. The
// first one is posted as its own card (with the reply that continues that agent); later ones within
// the window edit that card, reposting a fresh summary card once agentDigestRenotify has elapsed or
// after a quiet trailing interval so a burst is coalesced without staying silent for the whole window.
const agentDigestWindow = 30 * time.Minute

// agentDigestRenotify caps how long a digest card may be silently edited before a fresh summary card
// is posted (either on the next arrival or via the debounced trailing flush timer). Feishu card
// updates do not produce a new message notification, so without reposting a burst would trigger no
// further alerts until the window resets.
const agentDigestRenotify = 10 * time.Minute

// agentDigestMost is how many recent entries the card shows; total still counts every entry.
const agentDigestMost = 8

type agentDigestEntry struct {
	machine, session  string
	head, text, place string
}

type agentDigest struct {
	mu           sync.Mutex // the window's state; always acquired after postMu, never before
	postMu       sync.Mutex // one post, edit, or flush at a time, keeping completions ordered and the window to one active card
	opened       time.Time
	cardPostedAt time.Time
	total        int
	messageID    string
	entries      []agentDigestEntry
	dirty        bool   // true when the window holds completions not yet announced by a new post
	flushGen     uint64 // monotonic token invalidating superseded PostLater flush callbacks
}

// digestAgentDone records a normal completion. The first completion of a window uses the ordinary
// single-Agent card; later ones in the same window update it into a summary, posting a fresh
// summary card once agentDigestRenotify has passed since the current card was posted (or if editing
// fails without rate-limiting).
func (l *Layer) digestAgentDone(ctx context.Context, s core, to assistantwire.SessionRef, v assistantwire.LarkAgentDone) {
	g := &l.done
	g.postMu.Lock() // network posts and edits run serialized so concurrent completions stay in order
	defer g.postMu.Unlock()
	now := s.h.PostNow()
	g.mu.Lock()
	if g.opened.IsZero() || now.Sub(g.opened) >= agentDigestWindow {
		g.opened, g.cardPostedAt, g.total, g.messageID, g.entries, g.dirty = now, time.Time{}, 0, "", nil, false
		g.flushGen++
	}
	g.total++
	g.dirty = true
	entry := agentDigestEntry{
		machine: to.MachineID, session: to.SessionID, head: v.Head, text: v.Text, place: v.Place,
	}
	if len(g.entries) < agentDigestMost {
		g.entries = append(g.entries, entry)
	} else {
		copy(g.entries, g.entries[1:])
		g.entries[len(g.entries)-1] = entry
	}
	windowOpened := g.opened
	first, messageID, cardPostedAt := g.total == 1, g.messageID, g.cardPostedAt
	entries, total := append([]agentDigestEntry(nil), g.entries...), g.total
	g.mu.Unlock()

	// First in the window: the ordinary card, so a single completion still reads and replies as before.
	if first {
		card, fallback := agentDoneCard(s.botLang(ctx), v.Head, v.Text, v.Place, v.Secondary, v.AwaitsReply,
			s.openButton(ctx, to.MachineID, to.SessionID))
		mid, err := s.botPost(ctx, "", card, fallback)
		if err != nil {
			s.logf("bots: agent done: %v", err)
			return
		}
		g.mu.Lock()
		updated := g.opened.Equal(windowOpened) && g.messageID == ""
		if updated {
			g.messageID = mid
			g.cardPostedAt = now
			g.dirty = false
			g.flushGen++
		}
		g.mu.Unlock()
		if v.ThreadTitle != "" {
			s.rememberBotThread(mid, botTarget{Kind: targetAgent, MachineID: to.MachineID, SessionID: to.SessionID}, v.ThreadTitle)
		}
		if updated {
			g.armFlush(s, windowOpened, mid)
		}
		return
	}
	card, fallback := agentDigestCard(s.botLang(ctx), s, ctx, entries, total)
	if messageID == "" || cardPostedAt.IsZero() || now.Sub(cardPostedAt) >= agentDigestRenotify {
		// Either no card was recorded yet, or the current card has only been silently edited for at
		// least agentDigestRenotify (Feishu card edits do not notify): post a fresh summary card.
		g.postDigestCard(ctx, s, windowOpened, messageID, now, card, fallback, true)
		return
	}
	if err := s.botUpdateCard(ctx, messageID, card); err != nil {
		s.logf("bots: agent digest update: %v", err)
		if botcard.RateLimited(err) {
			// Do not post a replacement card under rate limiting; keep tracking messageID and rely
			// on the trailing flush timer (or a later completion) once the burst settles.
			g.armFlush(s, windowOpened, messageID)
			return
		}
		replaceID := messageID
		if botcard.MessageGone(err) {
			// The card was withdrawn or deleted: forget it before reposting so a fallback failure
			// does not keep retrying updates against a gone message.
			g.mu.Lock()
			if g.opened.Equal(windowOpened) && g.messageID == messageID {
				g.messageID = ""
				g.cardPostedAt = time.Time{}
				g.flushGen++
			}
			g.mu.Unlock()
			replaceID = ""
		}
		// Fall back to posting a fresh summary card so the completion is not silently lost.
		g.postDigestCard(ctx, s, windowOpened, replaceID, now, card, fallback, true)
		return
	}
	// The summary holds several agents: replying to it is no longer a reply to the first one.
	s.rememberBotThread(messageID, botTarget{Kind: targetMain}, i18n.T(s.botLang(ctx), "assistant-feishu_cards.agent_digest_title"))
	g.armFlush(s, windowOpened, messageID)
}

// postDigestCard posts a new summary card and updates the open digest window to track it. When arm
// is true, it also arms the trailing flush timer for the new card. Caller must hold g.postMu.
func (g *agentDigest) postDigestCard(ctx context.Context, s core, windowOpened time.Time, replaceID string, now time.Time, card *botcard.Card, fallback string, arm bool) {
	mid, err := s.botPost(ctx, "", card, fallback)
	if err != nil {
		s.logf("bots: agent digest: %v", err)
		return
	}
	g.mu.Lock()
	updated := g.opened.Equal(windowOpened) && (g.messageID == replaceID || g.messageID == "")
	if updated {
		g.messageID = mid
		g.cardPostedAt = now
		g.dirty = false
		g.flushGen++
	}
	g.mu.Unlock()
	s.rememberBotThread(mid, botTarget{Kind: targetMain}, i18n.T(s.botLang(ctx), "assistant-feishu_cards.agent_digest_title"))
	if updated && arm {
		g.armFlush(s, windowOpened, mid)
	}
}

// armFlush schedules a debounced trailing summary post for messageID. Because Host.PostLater has no
// cancel handle, each arm increments flushGen so superseded callbacks exit as no-ops.
// Caller must hold g.postMu.
func (g *agentDigest) armFlush(s core, windowOpened time.Time, messageID string) {
	if messageID == "" {
		return
	}
	g.mu.Lock()
	if !g.opened.Equal(windowOpened) || g.messageID != messageID {
		g.mu.Unlock()
		return
	}
	g.flushGen++
	gen := g.flushGen
	g.mu.Unlock()
	s.h.PostLater(agentDigestRenotify, func() {
		g.flushDigest(s, windowOpened, messageID, gen)
	})
}

// flushDigest posts a closing summary card when a burst stops after silent edits on messageID. It
// does not re-arm a timer on its own, avoiding periodic reposts while idle.
func (g *agentDigest) flushDigest(s core, windowOpened time.Time, messageID string, gen uint64) {
	baseCtx := s.runCtx()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if baseCtx.Err() != nil {
		return
	}
	g.postMu.Lock()
	defer g.postMu.Unlock()
	g.mu.Lock()
	if g.flushGen != gen || !g.opened.Equal(windowOpened) || g.messageID != messageID || !g.dirty || len(g.entries) == 0 {
		g.mu.Unlock()
		return
	}
	entries, total := append([]agentDigestEntry(nil), g.entries...), g.total
	g.mu.Unlock()

	ctx, cancel := context.WithTimeout(s.sendAs(baseCtx, "agent_done", "", ""), pushTimeout)
	defer cancel()
	if f, ready := s.feishuFeatures(ctx); !ready || !f.Pushes {
		return
	}
	card, fallback := agentDigestCard(s.botLang(ctx), s, ctx, entries, total)
	g.postDigestCard(ctx, s, windowOpened, messageID, s.h.PostNow(), card, fallback, false)
}

func agentDigestCard(l i18n.Lang, s core, ctx context.Context, entries []agentDigestEntry, total int) (*botcard.Card, string) {
	title := i18n.T(l, "assistant-feishu_cards.agent_digest_title")
	head := title + " · " + strconv.Itoa(total)
	card := botcard.NewCard(head, botcard.Green, head).
		Subtitle(i18n.T(l, "assistant-feishu_cards.agent_digest_note", i18n.Args{"count": total}))
	var fb strings.Builder
	fb.WriteString(head + "\n")
	for i, e := range entries {
		if i > 0 {
			card.HR()
		}
		line := "**" + botcard.EscapeMarkdown(clip(oneLine(e.head), 80)) + "**"
		if e.place != "" {
			line += " · " + botcard.EscapeMarkdown(e.place)
		}
		card.Markdown(line)
		text := clip(sanitizeAgentDoneBody(oneLine(e.text)), 240)
		if text != "" {
			card.Markdown(botcard.CardMarkdown(text))
		}
		fb.WriteString("· " + clip(oneLine(e.head), 80) + "\n")
		if text != "" {
			fb.WriteString(text + "\n")
		}
		if i < 4 {
			if u := digestButtonURL(s.openButton(ctx, e.machine, e.session)); u != "" {
				card.AppendToLinks(botcard.PageBtn(clip(oneLine(e.head), 18), u))
			}
		}
	}
	if total > len(entries) {
		more := i18n.T(l, "assistant-feishu_cards.agent_digest_more", i18n.Args{"more": total - len(entries)})
		card.Note(more)
		fb.WriteString(more + "\n")
	}
	return card, strings.TrimSpace(fb.String())
}

// digestButtonURL is the page a link button opens; empty for a card without a web address.
func digestButtonURL(b botcard.Button) string {
	bs, _ := b["behaviors"].([]any)
	if len(bs) == 0 {
		return ""
	}
	m, _ := bs[0].(map[string]any)
	u, _ := m["default_url"].(string)
	return u
}
