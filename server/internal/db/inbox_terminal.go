package db

import "context"

// ConfirmedInboxTaskLinks is the governed terminal-settlement input. Suggested
// and rejected links never authorize changing an Inbox item.
func (d *DB) ConfirmedInboxTaskLinks(ctx context.Context) ([]TaskLinkRow, error) {
	return d.TaskLinks().listTaskLinks(ctx, nil, `kind = 'inbox_item' AND state = 'confirmed'`)
}
