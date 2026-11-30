package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A row is read back as it was written, newest first; empty JSON fields come back as empty objects.
func TestSentAsUserRecord(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 6, 8, 0, 0, 0, time.UTC)
	id, err := d.RecordSentAsUser(ctx, SentAsUser{At: at, Connector: "github", Action: "github_comment",
		Target: json.RawMessage(`{"ref":"example-org/example-repo#12"}`), Text: "Looks good.", Summary: "comment on example-org/example-repo#12",
		Origin:     json.RawMessage(`{"machine_id":"mac","session_id":"s1"}`),
		LetThrough: json.RawMessage(`{"kind":"card","interaction_id":"ix_1"}`)})
	if err != nil || id == 0 {
		t.Fatalf("record: %d %v", id, err)
	}
	if _, err := d.RecordSentAsUser(ctx, SentAsUser{At: at.Add(time.Minute), Connector: "mail", Action: "mail_send"}); err != nil {
		t.Fatal(err)
	}
	rows, next, err := d.SentAsUsers(ctx, 0, 0, "")
	if err != nil || next != 0 || len(rows) != 2 || rows[0].Connector != "mail" || rows[1].ID != id {
		t.Fatalf("rows %+v next %d %v", rows, next, err)
	}
	if string(rows[0].Target) != `{}` || string(rows[0].Origin) != `{}` || string(rows[0].LetThrough) != `{}` {
		t.Fatalf("empty fields: %s %s %s", rows[0].Target, rows[0].Origin, rows[0].LetThrough)
	}
	got := rows[1]
	var target struct{ Ref string }
	_ = json.Unmarshal(got.Target, &target)
	var through map[string]string
	_ = json.Unmarshal(got.LetThrough, &through)
	if !got.At.Equal(at) || got.Text != "Looks good." || got.Summary == "" || target.Ref != "example-org/example-repo#12" ||
		through["kind"] != "card" || through["interaction_id"] != "ix_1" || got.RecalledAt != nil || got.MessageRef != "" {
		t.Fatalf("read back %+v", got)
	}
}

// The ledger pages back by id, at most 200 rows at a time, and can be read for one connector.
func TestSentAsUserPaging(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	for i := range 5 {
		c := "github"
		if i%2 == 1 {
			c = "mail"
		}
		if _, err := d.RecordSentAsUser(ctx, SentAsUser{Connector: c, Action: c + "_x", Text: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	var texts []string
	var before int64
	for pages := 0; ; pages++ {
		rows, next, err := d.SentAsUsers(ctx, before, 2, "")
		if err != nil || len(rows) == 0 || len(rows) > 2 || pages > 2 {
			t.Fatalf("page %d: %+v %v", pages, rows, err)
		}
		for _, r := range rows {
			texts = append(texts, r.Text)
		}
		if next == 0 {
			break
		}
		if next != rows[len(rows)-1].ID {
			t.Fatalf("next %d is not the last id of %+v", next, rows)
		}
		before = next
	}
	if fmt.Sprint(texts) != "[4 3 2 1 0]" {
		t.Fatalf("paged: %v", texts)
	}
	rows, next, err := d.SentAsUsers(ctx, 0, 2, "mail")
	if err != nil || next != 0 || len(rows) != 2 || rows[0].Text != "3" || rows[1].Text != "1" {
		t.Fatalf("mail's: %+v next %d %v", rows, next, err)
	}
	// An exact fit has no next page.
	if rows, next, err = d.SentAsUsers(ctx, 0, 5, ""); err != nil || len(rows) != 5 || next != 0 {
		t.Fatalf("exact page: %d rows, next %d, %v", len(rows), next, err)
	}
	for i := range SentAsUserMost {
		if _, err := d.RecordSentAsUser(ctx, SentAsUser{Connector: "github", Action: "github_x", Text: fmt.Sprint("more ", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if rows, next, err = d.SentAsUsers(ctx, 0, 1000, ""); err != nil || len(rows) != SentAsUserMost || next == 0 {
		t.Fatalf("too many asked for: %d rows, next %d, %v", len(rows), next, err)
	}
}

func TestSentAsUsersForArchive(t *testing.T) {
	d, ctx := open(t), context.Background()
	// This local day starts on the previous UTC date. SQL compares instants, not dates.
	since := time.Date(2026, 11, 6, 0, 0, 0, 0, time.FixedZone("archive", 9*60*60))
	until := since.AddDate(0, 0, 1)
	record := func(connector string, at time.Time, text string) int64 {
		t.Helper()
		id, err := d.RecordSentAsUser(ctx, SentAsUser{At: at, Connector: connector, Action: "send",
			Target: json.RawMessage(`{"chat":"thread"}`), Text: text, MessageRef: "ref-" + text})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	record("example", since.Add(-time.Microsecond), "before")
	record("example", until, "until")
	record("other", since, "other connector")
	first := record("example", since.UTC(), "start")
	second := record("example", since.UTC(), "same time")
	last := record("example", until.Add(-time.Microsecond).UTC(), "end")
	// A complete day must not stop at the settings page's 200-row limit.
	for i := SentAsUserMost + 1; i > 0; i-- {
		record("example", since.Add(time.Duration(i)*time.Minute), fmt.Sprint(i))
	}
	recalled := until.Add(time.Hour)
	if ok, err := d.MarkSentAsUserRecalled(ctx, second, recalled); err != nil || !ok {
		t.Fatalf("recall: %v %v", ok, err)
	}
	rows, err := d.SentAsUsersForArchive(ctx, "example", since, until)
	if err != nil || len(rows) != SentAsUserMost+4 {
		t.Fatalf("archive: %d rows, %v", len(rows), err)
	}
	if rows[0].ID != first || rows[1].ID != second || rows[len(rows)-1].ID != last {
		t.Fatalf("boundary and tie order: %+v", rows)
	}
	if rows[1].RecalledAt == nil || !rows[1].RecalledAt.Equal(recalled) || rows[1].MessageRef != "ref-same time" ||
		string(rows[1].Target) != `{"chat": "thread"}` {
		t.Fatalf("lost matching metadata: %+v", rows[1])
	}
	for i, row := range rows {
		if row.Connector != "example" || row.At.Before(since) || !row.At.Before(until) ||
			(i > 0 && row.At.Before(rows[i-1].At)) {
			t.Fatalf("wrong candidate at %d: %+v", i, row)
		}
	}
	for _, bounds := range [][2]time.Time{{since, since}, {until, since}} {
		if rows, err := d.SentAsUsersForArchive(ctx, "example", bounds[0], bounds[1]); err != nil || len(rows) != 0 {
			t.Fatalf("empty interval: %+v %v", rows, err)
		}
	}
	if rows, err := d.SentAsUsersForArchive(ctx, "", since, until); err != nil || len(rows) != 0 {
		t.Fatalf("an empty connector must not read every connector: %+v %v", rows, err)
	}
}

// A prepared query must use both connector and time in its index conditions after pgx starts using a generic plan.
func TestSentAsUsersForArchiveIndexed(t *testing.T) {
	d, ctx := open(t), context.Background()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO sent_as_user (connector, action, at)
		SELECT 'example-' || (g % 40), 'send', '2026-11-06T00:00:00Z'::timestamptz - g * interval '1 minute'
		FROM generate_series(1, 6000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `ANALYZE sent_as_user`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `PREPARE archive_sends(text, timestamptz, timestamptz) AS `+sentAsUsersForArchiveSQL); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = tx.Exec(ctx, `DEALLOCATE archive_sends`) }()
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = `+mode); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, `EXPLAIN EXECUTE archive_sends('example-7', '2026-11-05T00:00:00Z', '2026-11-06T00:00:00Z')`)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		plan := strings.Join(lines, "\n")
		if !strings.Contains(plan, "sent_as_user_connector_at") || strings.Contains(plan, "Seq Scan") {
			t.Fatalf("%s did not use the archive index:\n%s", mode, plan)
		}
	}
}

// Prune deletes what is older than the cut and nothing else.
func TestSentAsUserPrune(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now()
	for _, age := range []time.Duration{100 * 24 * time.Hour, 91 * 24 * time.Hour, 89 * 24 * time.Hour, time.Hour} {
		if _, err := d.RecordSentAsUser(ctx, SentAsUser{At: now.Add(-age), Connector: "github", Action: "github_comment", Text: age.String()}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := d.PruneSentAsUser(ctx, now.Add(-90*24*time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("pruned %d %v", n, err)
	}
	rows, _, _ := d.SentAsUsers(ctx, 0, 10, "")
	if len(rows) != 2 {
		t.Fatalf("left %+v", rows)
	}
}

// A row is read by its id, with every column; an id that is not there is not an error.
func TestSentAsUserByID(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 6, 8, 0, 0, 0, time.UTC)
	id, err := d.RecordSentAsUser(ctx, SentAsUser{At: at, Connector: "github", Action: "github_comment", MessageRef: "3000000001",
		Target: json.RawMessage(`{"ref":"example-org/example-repo#12"}`), Text: "Looks good.", Summary: "comment on example-org/example-repo#12",
		Origin: json.RawMessage(`{"machine_id":"mac"}`), LetThrough: json.RawMessage(`{"kind":"card","interaction_id":"ix_1"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.RecordSentAsUser(ctx, SentAsUser{Connector: "mail", Action: "mail_send"}); err != nil {
		t.Fatal(err)
	}
	row, ok, err := d.SentAsUserByID(ctx, id)
	if err != nil || !ok || row.ID != id || !row.At.Equal(at) || row.Connector != "github" || row.Action != "github_comment" ||
		row.MessageRef != "3000000001" || row.Text != "Looks good." || row.Summary != "comment on example-org/example-repo#12" ||
		row.RecalledAt != nil || string(row.Target) != `{"ref": "example-org/example-repo#12"}` ||
		string(row.Origin) != `{"machine_id": "mac"}` || string(row.LetThrough) != `{"kind": "card", "interaction_id": "ix_1"}` {
		t.Fatalf("%+v %v %v", row, ok, err)
	}
	if row, ok, err := d.SentAsUserByID(ctx, id+100); err != nil || ok || row.ID != 0 {
		t.Fatalf("a row that is not there: %+v %v %v", row, ok, err)
	}
}

// Marking a row recalled sets its recalled_at once and touches nothing else: not another column, not another row, and
// not the time of the first mark when it is asked again.
func TestSentAsUserMarkRecalled(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	record := func(text string) int64 {
		t.Helper()
		id, err := d.RecordSentAsUser(ctx, SentAsUser{Connector: "github", Action: "github_comment", MessageRef: "7", Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first, other := record("first"), record("other")
	before, _, _ := d.SentAsUserByID(ctx, first)

	at := time.Date(2026, 11, 7, 9, 30, 0, 0, time.UTC)
	if done, err := d.MarkSentAsUserRecalled(ctx, first, at); err != nil || !done {
		t.Fatalf("first mark: %v %v", done, err)
	}
	row, _, _ := d.SentAsUserByID(ctx, first)
	if row.RecalledAt == nil || !row.RecalledAt.Equal(at) {
		t.Fatalf("recalled_at %v, want %v", row.RecalledAt, at)
	}
	row.RecalledAt = nil
	if gotJSON, _ := json.Marshal(row); string(gotJSON) != mustJSON(t, before) {
		t.Fatalf("another column changed:\n%s\n%s", gotJSON, mustJSON(t, before))
	}
	if done, err := d.MarkSentAsUserRecalled(ctx, first, at.Add(time.Hour)); err != nil || done {
		t.Fatalf("second mark: %v %v", done, err)
	}
	if row, _, _ := d.SentAsUserByID(ctx, first); row.RecalledAt == nil || !row.RecalledAt.Equal(at) {
		t.Fatalf("the first mark was moved to %v", row.RecalledAt)
	}
	if done, err := d.MarkSentAsUserRecalled(ctx, other+100, at); err != nil || done {
		t.Fatalf("a row that is not there: %v %v", done, err)
	}
	if row, _, _ := d.SentAsUserByID(ctx, other); row.RecalledAt != nil {
		t.Fatalf("another row was marked: %v", row.RecalledAt)
	}
	rows, _, _ := d.SentAsUsers(ctx, 0, 10, "")
	if len(rows) != 2 || rows[1].ID != first || rows[1].RecalledAt == nil || rows[0].RecalledAt != nil {
		t.Fatalf("the list: %+v", rows)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSentAsUserExactMessageReceipt(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	at := time.Now().UTC()
	_, err := d.RecordSentAsUser(ctx, SentAsUser{At: at, Connector: "larkcli", Action: "send", MessageRef: "om_example_sent"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		message string
		since   time.Time
		want    bool
	}{
		{"om_example_sent", at.Add(-time.Minute), true},
		{"om_example_other", at.Add(-time.Minute), false},
		{"om_example_sent", at.Add(time.Minute), false},
	} {
		got, err := d.HasSentAsUserMessage(ctx, tc.message, tc.since)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v, error %v, want %v", tc.message, got, err, tc.want)
		}
	}
}

func TestSentAsUserSetResult(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	id, err := d.RecordSentAsUser(ctx, SentAsUser{
		Connector:  "larkcli",
		Action:     "message_send",
		Target:     json.RawMessage(`{"chat":"oc_example","identity":"bot"}`),
		Text:       "hello",
		LetThrough: json.RawMessage(`{"kind":"card","outcome":"pending"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetSentAsUserResult(ctx, id, "sent", "  om_example_sent  "); err != nil {
		t.Fatal(err)
	}
	row, ok, err := d.SentAsUserByID(ctx, id)
	if err != nil || !ok || row.MessageRef != "om_example_sent" {
		t.Fatalf("after first result: row=%+v ok=%v err=%v", row, ok, err)
	}
	var through map[string]string
	_ = json.Unmarshal(row.LetThrough, &through)
	if through["outcome"] != "sent" || through["kind"] != "card" {
		t.Fatalf("let_through = %s", row.LetThrough)
	}

	// Repeated updates must never overwrite an already-recorded message_ref.
	if err := d.SetSentAsUserResult(ctx, id, "sent", "om_different_ref"); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSentAsUserOutcome(ctx, id, "already_delivered"); err != nil {
		t.Fatal(err)
	}
	row, _, err = d.SentAsUserByID(ctx, id)
	if err != nil || row.MessageRef != "om_example_sent" {
		t.Fatalf("message_ref changed on repeat update: row=%+v err=%v", row, err)
	}
	through = nil
	_ = json.Unmarshal(row.LetThrough, &through)
	if through["outcome"] != "already_delivered" {
		t.Fatalf("outcome not updated: %s", row.LetThrough)
	}

	// Oversize or empty refs leave message_ref empty.
	id2, err := d.RecordSentAsUser(ctx, SentAsUser{
		Connector:  "larkcli",
		Action:     "message_send",
		LetThrough: json.RawMessage(`{"outcome":"pending"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetSentAsUserResult(ctx, id2, "sent", strings.Repeat("x", 201)); err != nil {
		t.Fatal(err)
	}
	row2, _, err := d.SentAsUserByID(ctx, id2)
	if err != nil || row2.MessageRef != "" {
		t.Fatalf("oversize ref was persisted: %+v %v", row2, err)
	}
}

func TestSentAsUserSetSettlement(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	id, err := d.RecordSentAsUser(ctx, SentAsUser{
		Connector:  "plugone",
		Action:     "message_send",
		Target:     json.RawMessage(`{"chat":"oc_example_group","identity":"user","connector":"plugone"}`),
		Text:       "hello plugin",
		LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"plugone:user","outcome":"pending"}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Merge new recall metadata while preserving hub-owned identity/chat/connector keys and dropping command.
	if err := d.SetSentAsUserSettlement(ctx, id, "sent", "om_plug_123", "outbound_send", map[string]string{
		"conversation": "feed_example_42",
		"account":      "1",
		"identity":     "bot",      // must NOT overwrite existing hub key "user"
		"chat":         "oc_other", // must NOT overwrite existing hub key
		"command":      "evil_cmd", // reserved gate key must be stripped
		"Command":      "evil_cmd", // case-folded reserved gate key must be stripped
	}); err != nil {
		t.Fatal(err)
	}

	row, ok, err := d.SentAsUserByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("read back: ok=%v err=%v", ok, err)
	}
	if row.MessageRef != "om_plug_123" || row.Action != "outbound_send" {
		t.Fatalf("settled row = %+v", row)
	}
	var through map[string]string
	_ = json.Unmarshal(row.LetThrough, &through)
	if through["outcome"] != "sent" || through["selected_sender"] != "plugone:user" {
		t.Fatalf("let_through = %s", row.LetThrough)
	}
	var target map[string]string
	_ = json.Unmarshal(row.Target, &target)
	if target["conversation"] != "feed_example_42" || target["account"] != "1" ||
		target["chat"] != "oc_example_group" || target["identity"] != "user" || target["connector"] != "plugone" {
		t.Fatalf("merged target = %+v", target)
	}
	if _, hasCmd := target["command"]; hasCmd {
		t.Fatalf("reserved command key leaked into target: %+v", target)
	}
	if _, hasCmd := target["Command"]; hasCmd {
		t.Fatalf("reserved Command key leaked into target: %+v", target)
	}

	// Subsequent call after pending -> sent cannot overwrite action or message_ref.
	if err := d.SetSentAsUserSettlement(ctx, id, "sent", "om_other", "mutated_action", nil); err != nil {
		t.Fatal(err)
	}
	row, _, err = d.SentAsUserByID(ctx, id)
	if err != nil || row.MessageRef != "om_plug_123" || row.Action != "outbound_send" {
		t.Fatalf("after second settlement: %+v err=%v", row, err)
	}
}

func TestSentAsUserSettlementSanitizers(t *testing.T) {
	// Non-gate action token validation rejects gate-like "METHOD /path", whitespace, BiDi, and slashes.
	for _, bad := range []string{"", "POST /messages", "GET /v1/send", "action with space", "a/b", "act\u202eevil", "act\u2028x"} {
		if got := cleanSentAsUserRecallAction(bad); got != "" {
			t.Fatalf("cleanSentAsUserRecallAction(%q) = %q, want empty", bad, got)
		}
	}
	for _, good := range []string{"outbound_send", "message_send", "plug.send:v1-ok"} {
		if got := cleanSentAsUserRecallAction(good); got != good {
			t.Fatalf("cleanSentAsUserRecallAction(%q) = %q, want %q", good, got, good)
		}
	}

	// Token sanitizer filters BiDi and Unicode line/paragraph separators.
	if got := cleanSentAsUserToken("ok\u202ebad", 64); got != "" {
		t.Fatalf("BiDi token was not rejected: %q", got)
	}
	if got := cleanSentAsUserToken("ok\u2028bad", 64); got != "" {
		t.Fatalf("line separator token was not rejected: %q", got)
	}

	// Reserved keys stripped case-insensitively from target merge.
	merged := cleanSentAsUserTargetMerge(map[string]string{
		"command":      "fake",
		"Command":      "fake2",
		"chat":         "oc_spoof",
		"Identity":     "bot",
		"connector":    "other",
		"conversation": "feed_ok",
		"bad_bidi":     "val\u202e",
	})
	var got map[string]string
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["conversation"] != "feed_ok" {
		t.Fatalf("cleanSentAsUserTargetMerge = %+v, want only conversation=feed_ok", got)
	}
}
