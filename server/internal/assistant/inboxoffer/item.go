package inboxoffer

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Item is what an Inbox item's reply affordances depend on: how a reply goes back, whether it is open, the suggestion
// waiting on it and what keeps the AI from drafting on it. The zero Item is no item; only NewItem makes one, and every
// method raises a defect on it.
type Item struct {
	channel Channel
	life    Life
	card    Card
	guard   Guard
}

// NewItem is the item reached by channel, in life, with card waiting on it and guard over its drafts. A zero part is a
// defect.
func NewItem(channel Channel, life Life, card Card, guard Guard) Item {
	switch {
	case channel == Channel{}:
		defect.Raise("inboxoffer.NewItem", "the zero Channel")
	case life == Life{}:
		defect.Raise("inboxoffer.NewItem", "the zero Life")
	case card == Card{}:
		defect.Raise("inboxoffer.NewItem", "the zero Card")
	case guard == Guard{}:
		defect.Raise("inboxoffer.NewItem", "the zero Guard")
	}
	return Item{channel: channel, life: life, card: card, guard: guard}
}

// CanReply says whether a reply typed here can go out: the item has a way back to its source. A done item keeps it, as
// a reply from one still goes out.
func (i Item) CanReply() bool {
	i.known("inboxoffer.Item.CanReply")
	return i.channel.answers("inboxoffer.Item.CanReply")
}

// CanDraft says whether Draft reply is offered: the item can be answered, is open, has no suggested reply waiting for
// confirmation (its card already offers the words), and nothing keeps the AI from drafting on it.
func (i Item) CanDraft() bool {
	i.known("inboxoffer.Item.CanDraft")
	return i.channel.answers("inboxoffer.Item.CanDraft") && i.life == LifeOpen() && i.card != CardReply() && i.guard == GuardFree()
}

// known raises a defect when i is the zero Item, which no method takes; op names the method it was handed to.
func (i Item) known(op string) {
	if i == (Item{}) {
		defect.Raise(op, "the zero Item")
	}
}
