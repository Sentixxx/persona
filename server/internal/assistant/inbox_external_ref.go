package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func externalNode(kind, id string) assistantwire.ExternalRefNode {
	return inboxview.ExternalNode(kind, id)
}

func (b *inboxBook) setConnectorExternalPath(it *InboxItem, thing connector.InboxThing) {
	b.srcMu.RLock()
	via := b.vias[it.Source].connector
	b.srcMu.RUnlock()
	setInboxExternalPath(it, via, thing)
}

func setInboxExternalPath(it *InboxItem, via string, thing connector.InboxThing) {

	var account, mailbox, thread, feed string
	var channel int
	if it.Mail != nil {
		account, mailbox, thread = it.Mail.AccountID, it.Mail.Mailbox, it.Mail.Thread
	}
	if it.Lark != nil {
		feed, channel = it.Lark.FeedID, it.Lark.AccountID
	}
	ref := inboxview.SourceRef(it.Source, via, inboxPostSource, it.Mail != nil,
		account, mailbox, thread, it.Lark != nil, feed, channel, thing)
	it.ExternalPath, _ = externalbindingadapt.Path(ref)
}

func githubExternalRef(thing connector.InboxThing) assistantwire.ExternalRef {
	return inboxview.GitHubRef(thing)
}

func inboxExternalTag(tags []connector.Tag, key string) string {
	return inboxview.ThingTag(tags, key)
}

func inboxExternalEventIDs(it *InboxItem) []string {
	var message, reply, link string
	var generation uint32
	if it.Mail != nil {
		message, generation = it.Mail.MessageID, it.Mail.Generation
	}
	if it.Lark != nil {
		reply = it.Lark.ReplyTo
	}
	if it.Connector != nil {
		link = it.Connector.URL
	}
	return inboxview.ExternalEventIDs(it.ExternalPath, it.Last, message, generation, reply, link)
}
