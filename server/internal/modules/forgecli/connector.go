package forgecli

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	eventKind = "forge_event"
	authKind  = "forge_auth_expired"
)

type source struct {
	cfg    provider
	store  assistantwire.LocalConnectorStore
	host   assistantwire.LocalConnectorHost
	runner *commandRunner
	notice chan struct{}
	sendMu sync.Mutex // a restarted watcher can overlap the old watcher's last drain
}

func newSource(p provider, store assistantwire.LocalConnectorStore, host assistantwire.LocalConnectorHost) assistantwire.LocalConnector {
	s := &source{cfg: p, store: store, host: host, runner: newRunner(p), notice: make(chan struct{}, 1)}
	reads := &ciTools{source: s}
	writes := &commentTools{source: s}
	switch {
	case len(p.log) != 0 && len(p.comment) != 0:
		return &fullSource{source: s, ciTools: *reads, commentTools: *writes}
	case len(p.log) != 0:
		return reads
	case len(p.comment) != 0:
		return writes
	default:
		return s
	}
}

// Use one embedded source for the shared connector capabilities.
type fullSource struct {
	*source
	ciTools
	commentTools
}

func (s *source) ID() string   { return "forgecli" + s.cfg.id }
func (s *source) Name() string { return s.cfg.title }

func (s *source) Manifest() connectorwire.Manifest {
	m := connectorwire.Manifest{
		Capabilities: []connectorwire.Capability{connectorwire.CapInbox, connectorwire.CapEvents},
		Kinds:        []string{eventKind, authKind},
	}
	if len(s.cfg.log) != 0 {
		m.Capabilities = append(m.Capabilities, connectorwire.CapTools)
		m.AgentTools = append(m.AgentTools, s.ID()+"_fetch_ci_log")
	}
	if len(s.cfg.comment) != 0 {
		m.Capabilities = append(m.Capabilities, connectorwire.CapActions)
		m.ConfirmAlways = []string{s.ID() + "_post_comment"}
	}
	return m
}

func (s *source) InboxKindDescriptions() map[string]string {
	lang := i18n.Resolve(s.host.Language())
	return map[string]string{
		eventKind: i18n.T(lang, "forge-cli.event_kind"),
		authKind:  i18n.T(lang, "forge-cli.auth_kind"),
	}
}

func (s *source) Watch(ctx context.Context, changed func(connectorwire.Scope)) error {
	ticker := time.NewTicker(pollEvery)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !s.host.InboxBlocked(s.ID()) {
			dirty, err := s.poll(ctx, time.Now().UTC())
			if err != nil && ctx.Err() == nil {
				s.host.Logf("%s: poll: %v", s.ID(), err)
			}
			if dirty {
				changed(connectorwire.ScopeInbox)
			}
			dirty, err = s.sendPending(ctx)
			if err != nil && ctx.Err() == nil {
				s.host.Logf("%s: %v", s.ID(), err)
			}
			if dirty {
				changed(connectorwire.ScopeInbox)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.notice:
			changed(connectorwire.ScopeInbox)
		case <-ticker.C:
		}
	}
}

func (s *source) Collect(ctx context.Context) ([]connectorwire.InboxThing, error) {
	state, err := s.state(ctx)
	if err != nil {
		return nil, err
	}
	state.pruneInbox(time.Now().UTC())
	lang := i18n.Resolve(s.host.Language())
	things := make([]connectorwire.InboxThing, 0, len(state.Inbox))
	for _, row := range state.Inbox {
		things = append(things, s.inboxThing(lang, row))
	}
	return things, nil
}

func (s *source) Reply(context.Context, connectorwire.InboxReply) error {
	return connectorwire.ErrCannotReply
}

func (s *source) inboxThing(lang i18n.Lang, row inboxEntry) connectorwire.InboxThing {
	if row.Event == nil {
		return connectorwire.InboxThing{
			Thread: "auth", Last: row.Receipt, At: row.Received, Kind: authKind, Tier: connectorwire.TierFYI,
			Title:   i18n.T(lang, "forge-cli.login_title", i18n.Args{"provider": i18n.Verbatim(s.cfg.title)}),
			Preview: i18n.T(lang, "forge-cli.login_notice"),
		}
	}
	e := *row.Event
	thing := connectorwire.InboxThing{
		Thread: row.Receipt, Last: row.Receipt, At: row.Received, Kind: eventKind,
		Title: e.Repo, Label: e.Kind, Sender: e.Author, URL: e.URL, Tier: connectorwire.TierFYI,
		Preview: i18n.T(lang, "forge-cli.event_preview", i18n.Args{"thread": i18n.Verbatim(e.Thread), "kind": i18n.Verbatim(e.Kind)}),
		Tags:    []connectorwire.Tag{{Key: connectorwire.TagRepo, Value: e.Repo}, {Key: connectorwire.TagSender, Value: e.Author}},
	}
	if row.Advise {
		thing.Tier = connectorwire.TierAction
		thing.Context = i18n.T(lang, "forge-cli.advise_request", i18n.Args{"details": i18n.Verbatim(s.eventText(lang, e))})
	}
	return thing
}

func (s *source) sessionMessage(e event) string {
	lang := i18n.Resolve(s.host.Language())
	return i18n.T(lang, "forge-cli.session_event", i18n.Args{"provider": i18n.Verbatim(s.cfg.title), "details": i18n.Verbatim(s.eventText(lang, e))})
}

func (s *source) eventText(lang i18n.Lang, e event) string {
	return i18n.T(lang, "forge-cli.event_details", i18n.Args{
		"repo": i18n.Verbatim(e.Repo), "author": i18n.Verbatim(e.Author), "thread": i18n.Verbatim(e.Thread),
		"kind": i18n.Verbatim(e.Kind), "url": i18n.Verbatim(e.URL), "time": e.UpdatedAt.Format(time.RFC3339Nano),
	})
}
