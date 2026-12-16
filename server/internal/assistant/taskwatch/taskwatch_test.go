package taskwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/taskwatch/taskwatchtest"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
)

// fakeTopic is a mock chat topic: messages newest first, the reading account's own and bots left out like the reader.
type fakeTopic struct {
	mu       sync.Mutex
	chat     string
	thread   string
	account  connectorwire.LarkOpenID
	messages []connectorwire.LarkReplyMessage
	reads    int
	since    []time.Time
	now      func() time.Time
}

func (f *fakeTopic) post(id, sender string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := at.Truncate(time.Minute)
	f.messages = append(f.messages, connectorwire.LarkReplyMessage{ID: connectorwire.LarkMessageID(id),
		SenderID: connectorwire.LarkSenderID(sender), SenderType: connectorwire.LarkSenderTypeUser,
		IDType: connectorwire.LarkSenderIDTypeOpenID, ChatID: connectorwire.LarkChatID(f.chat),
		ThreadID: connectorwire.LarkThreadID(f.thread), At: m, Before: m.Add(time.Minute)})
}

func (f *fakeTopic) read(_ context.Context, w connectorwire.LarkTopicWatch) (connectorwire.LarkTopicObservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	f.since = append(f.since, w.Since)
	if string(w.ChatID) != f.chat || string(w.ThreadID) != f.thread {
		return connectorwire.LarkTopicObservation{}, errors.New("not this topic")
	}
	var out []connectorwire.LarkReplyMessage
	for _, m := range f.messages {
		if connectorwire.LarkOpenID(m.SenderID) == f.account || m.Before.Before(w.Since) {
			continue
		}
		out = append(out, m)
	}
	w.Identity = connectorwire.LarkTopicIdentity{Brand: "brand", AppID: "app_1", AccountOpenID: f.account}
	return connectorwire.LarkTopicObservation{Watch: w, Messages: out, CheckedAt: f.now()}, nil
}

func threadTarget(chat, thread string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"chat_id":%q,"thread_id":%q,"root_message_id":"om_root"}`, chat, thread))
}

type rig struct {
	store *taskwatchtest.MemStore
	host  *fakeHost
	clk   *clock
	eng   Engine
}

func newRig(todos []string, providers ...Provider) *rig {
	r := &rig{store: taskwatchtest.NewMemStore(todos...), host: newFakeHost(), clk: newClock()}
	r.eng = NewEngine(r.store, NewRegistry(providers...), r.host).WithClock(r.clk.now).WithIDs(seq("tw_"))
	return r
}

func (r *rig) pass(t *testing.T) {
	t.Helper()
	r.clk.add(61 * time.Second)
	r.eng.Sweep(context.Background())
}

func TestLarkThreadRoutesOnlyIncrementalReplies(t *testing.T) {
	topic := &fakeTopic{chat: "oc_chat", thread: "omt_thread", account: "ou_me"}
	r := newRig([]string{"todo_a"}, NewLarkThread(topic.read, nil))
	topic.now = r.clk.now
	topic.post("om_old", "ou_bob", r.clk.t.Add(-time.Hour)) // history before binding
	w, created, err := r.eng.Bind(context.Background(), "todo_a", "sup", Spec{Kind: KindLarkThread, Target: threadTarget("oc_chat", "omt_thread")})
	if err != nil || !created {
		t.Fatalf("bind: %v %v", created, err)
	}
	r.pass(t) // baseline
	if got := r.host.got(); len(got) != 0 {
		t.Fatalf("baseline routed %v", got)
	}
	topic.post("om_self", "ou_me", r.clk.t) // our own message never counts
	r.pass(t)
	if got := r.host.got(); len(got) != 0 {
		t.Fatalf("own message routed %v", got)
	}
	r.clk.add(2 * time.Minute)
	topic.post("om_r1", "ou_alice", r.clk.t)
	topic.post("om_r2", "ou_carol", r.clk.t)
	r.pass(t)
	got := r.host.got()
	if len(got) != 1 || got[0].Todo != "todo_a" || got[0].Route != "notify" || !strings.HasSuffix(got[0].Key, "/om_r2") {
		t.Fatalf("routes %+v", got)
	}
	cur, _ := r.eng.Get(context.Background(), "todo_a", string(w.ID))
	if cur.Pending == nil || !cur.Pending.Delivered || !strings.Contains(cur.Pending.Summary, "2 new replies") || cur.Fires != 1 {
		t.Fatalf("pending %+v fires %d", cur.Pending, cur.Fires)
	}
	// The checkpoint moved: reading again finds nothing new, and the reader is asked from the newer checkpoint.
	r.pass(t)
	r.pass(t)
	if got := r.host.got(); len(got) != 1 {
		t.Fatalf("duplicate wake %+v", got)
	}
	if last := topic.since[len(topic.since)-1]; !last.Equal(r.clk.t.Add(-2*61*time.Second).Truncate(time.Minute)) && last.Before(w.CreatedAt.Truncate(time.Minute)) {
		t.Fatalf("checkpoint did not advance: %v", last)
	}
	// Another reply in the same minute as the checkpoint is still new.
	topic.post("om_r3", "ou_alice", r.clk.t.Add(-2*61*time.Second))
	r.pass(t)
	if got := r.host.got(); len(got) != 2 || !strings.HasSuffix(got[1].Key, "/om_r3") {
		t.Fatalf("same-minute reply %+v", got)
	}
}

func TestLarkThreadExcludesSendersAndValidates(t *testing.T) {
	topic := &fakeTopic{chat: "oc_chat", thread: "omt_t", account: "ou_me"}
	r := newRig([]string{"todo_a"}, NewLarkThread(topic.read, nil))
	topic.now = r.clk.now
	_, _, err := r.eng.Bind(context.Background(), "todo_a", "sup", Spec{Kind: KindLarkThread,
		Target:    json.RawMessage(`{"url":"https://links.example.com/client/thread/open?open_chat_id=oc_chat&open_thread_id=omt_t"}`),
		Condition: Condition{ExcludeSenders: []string{"ou_bot_like"}}})
	if err != nil {
		t.Fatal(err)
	}
	r.pass(t)
	r.clk.add(time.Minute)
	topic.post("om_x", "ou_bot_like", r.clk.t)
	r.pass(t)
	if got := r.host.got(); len(got) != 0 {
		t.Fatalf("excluded sender routed %v", got)
	}
	for _, bad := range []string{`{"chat_id":"oc chat","thread_id":"t"}`, `{"chat_id":"oc"}`, `{"url":"http://x/?open_chat_id=a&open_thread_id=b"}`,
		`{"url":"https://x/?open_chat_id=a&open_thread_id=b","chat_id":"other"}`} {
		if _, _, err := r.eng.Bind(context.Background(), "todo_a", "sup", Spec{Kind: KindLarkThread, Target: json.RawMessage(bad)}); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, _, err := r.eng.Bind(context.Background(), "todo_a", "sup", Spec{Kind: KindLarkThread, Target: threadTarget("a", "b"), Condition: Condition{On: []string{"ci_failed"}}}); err == nil {
		t.Error("accepted an MR condition on a thread")
	}
}

func TestWatchesNeverCrossTasks(t *testing.T) {
	a := &fakeTopic{chat: "oc_1", thread: "omt_a", account: "ou_me"}
	b := &fakeTopic{chat: "oc_1", thread: "omt_b", account: "ou_me"}
	read := func(ctx context.Context, w connectorwire.LarkTopicWatch) (connectorwire.LarkTopicObservation, error) {
		if w.ThreadID == "omt_a" {
			return a.read(ctx, w)
		}
		return b.read(ctx, w)
	}
	r := newRig([]string{"todo_a", "todo_b", "todo_c"}, NewLarkThread(read, nil))
	a.now, b.now = r.clk.now, r.clk.now
	ctx := context.Background()
	wa, _, _ := r.eng.Bind(ctx, "todo_a", "sup", Spec{Kind: KindLarkThread, Target: threadTarget("oc_1", "omt_a")})
	wb, _, _ := r.eng.Bind(ctx, "todo_b", "sup", Spec{Kind: KindLarkThread, Target: threadTarget("oc_1", "omt_b")})
	wc, _, _ := r.eng.Bind(ctx, "todo_c", "sup", Spec{Kind: KindLarkThread, Target: threadTarget("oc_1", "omt_a")}) // same topic, other task
	r.pass(t)
	r.clk.add(time.Minute)
	a.post("om_1", "ou_x", r.clk.t)
	r.pass(t)
	got := r.host.got()
	if len(got) != 2 {
		t.Fatalf("routes %+v", got)
	}
	seen := map[string]string{}
	for _, g := range got {
		seen[g.Todo] = g.Watch
	}
	if seen["todo_a"] != string(wa.ID) || seen["todo_c"] != string(wc.ID) || seen["todo_b"] != "" {
		t.Fatalf("cross-task routing %+v (b=%s)", got, wb.ID)
	}
}

func TestParkWakeAndRetryWithoutDuplicates(t *testing.T) {
	topic := &fakeTopic{chat: "oc", thread: "omt", account: "ou_me"}
	r := newRig([]string{"todo_p", "todo_q"}, NewLarkThread(topic.read, nil))
	topic.now = r.clk.now
	ctx := context.Background()
	wp, _, _ := r.eng.Bind(ctx, "todo_p", "sup", Spec{Kind: KindLarkThread, Target: threadTarget("oc", "omt")})
	wq, _, _ := r.eng.Bind(ctx, "todo_q", "sup", Spec{Kind: KindLarkThread, Target: threadTarget("oc", "omt")})
	r.host.parkedOn["todo_p"] = string(wp.ID)
	r.pass(t)
	r.clk.add(time.Minute)
	topic.post("om_1", "ou_x", r.clk.t)
	r.host.failNext = 1 // todo_q's supervisor route fails once
	r.pass(t)
	got := r.host.got()
	if len(got) != 1 || got[0].Route != "park" || got[0].Todo != "todo_p" {
		t.Fatalf("routes %+v", got)
	}
	q, _ := r.eng.Get(ctx, "todo_q", string(wq.ID))
	if q.Pending == nil || q.Pending.Delivered {
		t.Fatalf("failed route must stay pending: %+v", q.Pending)
	}
	readsBefore := topic.reads
	r.eng.Sweep(ctx) // no time passes: the retry needs no new read
	got = r.host.got()
	if len(got) != 2 || got[1].Todo != "todo_q" || got[1].Route != "notify" || topic.reads != readsBefore {
		t.Fatalf("retry %+v reads %d->%d", got, readsBefore, topic.reads)
	}
	for range 3 {
		r.pass(t)
	}
	if n := len(r.host.got()); n != 2 {
		t.Fatalf("duplicate deliveries: %d", n)
	}
}

func TestConcurrentWriterWinsAndNothingDoubles(t *testing.T) {
	topic := &fakeTopic{chat: "oc", thread: "omt", account: "ou_me"}
	r := newRig([]string{"todo_a"}, NewLarkThread(topic.read, nil))
	topic.now = r.clk.now
	ctx := context.Background()
	w, _, _ := r.eng.Bind(ctx, "todo_a", "sup", Spec{Kind: KindLarkThread, Target: threadTarget("oc", "omt")})
	r.pass(t)
	r.clk.add(time.Minute)
	topic.post("om_1", "ou_x", r.clk.t)
	once := true
	r.store.BeforeAdvance = func(a db.TodoWatchAdvance) {
		if once {
			once = false
			r.store.Mu.Lock()
			r.store.Rows[string(w.ID)].Version++ // another manager recorded first
			r.store.Mu.Unlock()
		}
	}
	r.pass(t)
	if got := r.host.got(); len(got) != 0 {
		t.Fatalf("a lost compare-and-swap must not route: %+v", got)
	}
	r.store.BeforeAdvance = nil
	r.pass(t)
	if got := r.host.got(); len(got) != 1 {
		t.Fatalf("routes %+v", got)
	}
}

func TestClosedTaskEndsItsWatches(t *testing.T) {
	topic := &fakeTopic{chat: "oc", thread: "omt", account: "ou_me"}
	r := newRig([]string{"todo_a"}, NewLarkThread(topic.read, nil))
	topic.now = r.clk.now
	ctx := context.Background()
	w, _, _ := r.eng.Bind(ctx, "todo_a", "sup", Spec{Kind: KindLarkThread, Target: threadTarget("oc", "omt")})
	r.host.closed["todo_a"] = true
	r.pass(t)
	cur, _ := r.eng.Get(ctx, "todo_a", string(w.ID))
	if cur.Status != "ended" || cur.Ended != "task closed" || topic.reads != 0 {
		t.Fatalf("watch %+v reads %d", cur, topic.reads)
	}
	// Rebinding an ended watch starts a fresh baseline.
	r.host.closed["todo_a"] = false
	again, created, err := r.eng.Bind(ctx, "todo_a", "sup", Spec{Kind: KindLarkThread, Target: threadTarget("oc", "omt")})
	if err != nil || !created || again.ID != w.ID || again.Status != "active" || again.Cursor != nil {
		t.Fatalf("rebind %+v %v %v", again, created, err)
	}
}

// mockMR is a code host whose request state the test changes.
type mockMR struct {
	mu   sync.Mutex
	snap MRSnapshot
	err  error
}

func (m *mockMR) set(s MRSnapshot) { m.mu.Lock(); m.snap = s; m.mu.Unlock() }
func (m *mockMR) read(context.Context, string) (MRSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snap, m.err
}

func TestMRStatusCIAndApprovalConditions(t *testing.T) {
	host := &mockMR{snap: MRSnapshot{State: "opened", CI: "running", Review: "required", Approvals: 0, HeadSHA: "aaa"}}
	r := newRig([]string{"todo_ci", "todo_any"}, NewMRStatus(host.read, nil, nil))
	ctx := context.Background()
	const mr = "https://code.example.com/group/proj/-/merge_requests/42/?tab=pipelines#note"
	wci, _, err := r.eng.Bind(ctx, "todo_ci", "sup", Spec{Kind: KindMRStatus, Target: json.RawMessage(`{"url":"` + mr + `"}`),
		Condition: Condition{On: []string{"ci_failed", "approved"}}})
	if err != nil {
		t.Fatal(err)
	}
	if wci.TargetKey != "https://code.example.com/group/proj/-/merge_requests/42" {
		t.Fatalf("key %s", wci.TargetKey)
	}
	if _, _, err := r.eng.Bind(ctx, "todo_any", "sup", Spec{Kind: KindGitHubPR, Target: json.RawMessage(`"` + mr + `"`)}); err != nil {
		t.Fatal(err)
	}
	r.pass(t) // baseline
	host.set(MRSnapshot{State: "opened", CI: "running", Review: "required", Approvals: 1, HeadSHA: "aaa"})
	r.pass(t) // an approval count moved: only "any" fires
	got := r.host.got()
	if len(got) != 1 || got[0].Todo != "todo_any" {
		t.Fatalf("routes %+v", got)
	}
	host.set(MRSnapshot{State: "opened", CI: "failed", Review: "required", Approvals: 1, HeadSHA: "aaa"})
	r.pass(t)
	got = r.host.got()
	if len(got) != 3 {
		t.Fatalf("ci failure routes %+v", got)
	}
	w, _ := r.eng.Get(ctx, "todo_ci", string(wci.ID))
	if w.Pending == nil || !strings.Contains(w.Pending.Summary, "ci running → failed") ||
		len(w.Pending.Changes) != 1 || w.Pending.Changes[0] != (Change{Field: "ci", From: "running", To: "failed"}) {
		t.Fatalf("summary %+v", w.Pending)
	}
	r.pass(t) // unchanged: nothing
	if n := len(r.host.got()); n != 3 {
		t.Fatalf("unchanged state routed again: %d", n)
	}
	host.set(MRSnapshot{State: "merged", CI: "success", Review: "approved", Approvals: 2, HeadSHA: "aaa"})
	r.pass(t)
	if n := len(r.host.got()); n != 5 {
		t.Fatalf("approval routes %d", n)
	}
	host.err = errors.New("host down")
	r.pass(t)
	w, _ = r.eng.Get(ctx, "todo_ci", string(wci.ID))
	if w.LastError == "" || len(r.host.got()) != 5 {
		t.Fatalf("read failure: %+v", w)
	}
}

func TestMRSnapshotNormalizationAndMatch(t *testing.T) {
	gl := NormalizeSnapshot(MRSnapshot{State: "locked", CI: "waiting_for_resource", Review: "unapproved", Approvals: -4})
	if gl != (MRSnapshot{State: "open", CI: "pending", Review: "pending", Approvals: -1}) {
		t.Fatalf("%+v", gl)
	}
	gh := NormalizeSnapshot(MRSnapshot{State: "open", CI: "failure", Review: "changes_requested"})
	if gh.CI != "failed" || gh.Review != "changes_requested" {
		t.Fatalf("%+v", gh)
	}
	ch := DiffSnapshots(MRSnapshot{State: "open", CI: "", Approvals: -1}, MRSnapshot{State: "closed", CI: "success", Approvals: 3})
	if len(ch) != 1 || ch[0].Field != "state" {
		t.Fatalf("unknown fields must not diff: %+v", ch)
	}
	for _, tc := range []struct {
		on   []string
		ch   []Change
		want bool
	}{
		{nil, ch, true},
		{[]string{"terminal"}, ch, true},
		{[]string{"merged"}, ch, false},
		{[]string{"ci_finished"}, []Change{{Field: "ci", From: "running", To: "canceled"}}, true},
		{[]string{"ci_finished"}, []Change{{Field: "ci", From: "pending", To: "running"}}, false},
		{[]string{"approval_changed"}, []Change{{Field: "approvals", From: "0", To: "1"}}, true},
		{[]string{"head_changed"}, []Change{{Field: "head", From: "a", To: "b"}}, true},
		{[]string{"approved"}, []Change{{Field: "review", From: "pending", To: "changes_requested"}}, false},
	} {
		if got := MatchMR(tc.on, tc.ch); got != tc.want {
			t.Errorf("MatchMR(%v, %v) = %v", tc.on, tc.ch, got)
		}
	}
	m := MRStatus{}
	for _, bad := range []string{`{"url":"ftp://x/a/merge_requests/1"}`, `{"url":"https://x/a/b/issues/1"}`, `{"url":"https://u:p@x/a/pull/1"}`} {
		if _, _, err := m.Normalize(json.RawMessage(bad), Condition{}); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, _, err := m.Normalize(json.RawMessage(`{"url":"https://x/a/b/pull/3"}`), Condition{On: []string{"reply"}}); err == nil {
		t.Error("accepted a thread condition on a request")
	}
}

func TestCommandProviderClaimsHostForMR(t *testing.T) {
	var asked []CommandRequest
	answer := `{"snapshot":{"state":"open","ci":"running","review":"pending","approvals":0}}`
	run := func(_ context.Context, argv []string, stdin []byte) ([]byte, error) {
		var req CommandRequest
		if err := json.Unmarshal(stdin, &req); err != nil {
			return nil, err
		}
		asked = append(asked, req)
		if argv[0] != "/opt/watch/review" {
			t.Errorf("argv %v", argv)
		}
		return []byte(answer), nil
	}
	cmds := func() []CommandConfig {
		return []CommandConfig{{Name: "review", Kinds: []string{KindMRStatus}, Hosts: []string{"review.example.com"}, Command: []string{"/opt/watch/review"}}}
	}
	builtin := &mockMR{err: errors.New("the built-in host must not be asked")}
	r := newRig([]string{"todo_a"}, NewMRStatus(builtin.read, cmds, run))
	ctx := context.Background()
	// A provider-claimed host accepts its own link shape (no /merge_requests/N needed).
	w, _, err := r.eng.Bind(ctx, "todo_a", "sup", Spec{Kind: KindMRStatus, Target: json.RawMessage(`{"url":"https://review.example.com/r/123"}`),
		Condition: Condition{On: []string{"ci_finished"}}})
	if err != nil {
		t.Fatal(err)
	}
	r.pass(t)
	answer = `{"snapshot":{"state":"open","ci":"success","review":"pending","approvals":0}}`
	r.pass(t)
	if got := r.host.got(); len(got) != 1 || len(asked) != 2 || asked[0].Version != 1 || asked[0].Kind != KindMRStatus || asked[0].Op != "observe" {
		t.Fatalf("routes %+v asked %+v", got, asked)
	}
	answer = `{"error":"token expired"}`
	r.pass(t)
	cur, _ := r.eng.Get(ctx, "todo_a", string(w.ID))
	if !strings.Contains(cur.LastError, "token expired") {
		t.Fatalf("provider error %q", cur.LastError)
	}
}

func TestExtensionWatchThroughRealProgram(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	script := filepath.Join(dir, "provider.sh")
	// The program reads the request, and answers an event once the state file says so.
	body := "#!/bin/sh\ncat >/dev/null\nif [ -f " + state + " ]; then printf '%s' '{\"cursor\":{\"rev\":2},\"event\":{\"key\":\"rev-2\",\"summary\":\"ticket moved to done\",\"changes\":[{\"field\":\"status\",\"from\":\"doing\",\"to\":\"done\"}]}}'; else printf '%s' '{\"cursor\":{\"rev\":1}}'; fi\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cmds := func() []CommandConfig {
		return []CommandConfig{{Name: "tickets", Kinds: []string{KindExtension}, Command: []string{script}, TimeoutSeconds: 10}}
	}
	r := newRig([]string{"todo_a"}, NewExtension(cmds, nil))
	ctx := context.Background()
	if _, _, err := r.eng.Bind(ctx, "todo_a", "sup", Spec{Kind: KindExtension, Target: json.RawMessage(`{"provider":"nope"}`)}); err == nil {
		t.Fatal("accepted an unconfigured provider")
	}
	w, _, err := r.eng.Bind(ctx, "todo_a", "sup", Spec{Kind: KindExtension, Target: json.RawMessage(`{"ticket":"T-1","provider":"tickets"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if w.TargetKey != `tickets:{"provider":"tickets","ticket":"T-1"}` {
		t.Fatalf("key %s", w.TargetKey)
	}
	r.pass(t)
	if err := os.WriteFile(state, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.pass(t)
	got := r.host.got()
	if len(got) != 1 || got[0].Key != "extension_watch:tickets:rev-2" {
		t.Fatalf("routes %+v (%v)", got, r.host.logs)
	}
	r.pass(t) // same event key again: the store keeps it delivered, the host dedups by key
	cur, _ := r.eng.Get(ctx, "todo_a", string(w.ID))
	if string(cur.Cursor) != `{"rev":2}` {
		t.Fatalf("cursor %s", cur.Cursor)
	}
}

func TestCommandConfigValidation(t *testing.T) {
	good := CommandConfig{Name: "p", Kinds: []string{KindMRStatus}, Hosts: []string{"h"}, Command: []string{"/bin/true"}}
	if err := ValidateCommand(good); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []CommandConfig{
		{Name: "p q", Kinds: []string{KindMRStatus}, Hosts: []string{"h"}, Command: []string{"/bin/true"}},
		{Name: "p", Kinds: []string{KindMRStatus}, Hosts: []string{"h"}, Command: []string{"true"}},
		{Name: "p", Kinds: []string{KindMRStatus}, Command: []string{"/bin/true"}},
		{Name: "p", Kinds: []string{"lark_thread"}, Hosts: []string{"h"}, Command: []string{"/bin/true"}},
		{Name: "p", Kinds: []string{KindExtension}, Command: []string{"/bin/true"}, TimeoutSeconds: 500},
	} {
		if ValidateCommand(bad) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if n := len(ValidCommands([]CommandConfig{good, {Name: "x"}}, nil)); n != 1 {
		t.Fatalf("valid %d", n)
	}
	if _, err := ExecRunner(context.Background(), []string{"/bin/sh", "-c", "head -c 300000 /dev/zero"}, nil); err == nil {
		t.Fatal("unbounded output accepted")
	}
}

func TestRegistryAndTool(t *testing.T) {
	host := &mockMR{snap: MRSnapshot{State: "open"}}
	r := newRig([]string{"todo_a"}, NewMRStatus(host.read, nil, nil), NewLarkThread(nil, nil))
	if err := r.eng.Registry().Register(NewMRStatus(nil, nil, nil)); err == nil {
		t.Fatal("a second mr_status provider was accepted")
	}
	if _, kind, ok := r.eng.Registry().Resolve(KindGitHubPR); !ok || kind != KindMRStatus {
		t.Fatal("github_pr alias")
	}
	ctx := context.Background()
	deny := func(id string) error {
		if id != "todo_a" {
			return errors.New("not your task")
		}
		return nil
	}
	if _, err := r.eng.RunTool(ctx, "sup", json.RawMessage(`{"action":"bind","todo_id":"todo_b","kind":"mr_status","target":{"url":"https://h/a/b/pull/1"}}`), deny); err == nil {
		t.Fatal("bound another task")
	}
	if _, err := r.eng.RunTool(ctx, "sup", json.RawMessage(`{"action":"bind","todo_id":"todo_a","kind":"carrier_pigeon","target":{}}`), deny); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("unknown kind: %v", err)
	}
	out, err := r.eng.RunTool(ctx, "sup", json.RawMessage(`{"action":"bind","todo_id":"todo_a","kind":"mr_status","target":{"url":"https://h/a/b/pull/1"},"condition":{"on":["terminal"]}}`), deny)
	if err != nil || !strings.Contains(out, "Bound watch tw_a") {
		t.Fatalf("%s %v", out, err)
	}
	out, err = r.eng.RunTool(ctx, "sup", json.RawMessage(`{"action":"bind","todo_id":"todo_a","kind":"github_pr","target":{"url":"https://h/a/b/pull/1/"}}`), deny)
	if err != nil || !strings.Contains(out, "Already bound") {
		t.Fatalf("%s %v", out, err)
	}
	out, err = r.eng.RunTool(ctx, "sup", json.RawMessage(`{"action":"list","todo_id":"todo_a"}`), deny)
	if err != nil || !strings.Contains(out, `"kind": "mr_status"`) {
		t.Fatalf("%s %v", out, err)
	}
	if _, err := r.eng.RunTool(ctx, "sup", json.RawMessage(`{"action":"unbind","todo_id":"todo_a","watch_id":"tw_a"}`), deny); err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.RunTool(ctx, "sup", json.RawMessage(`{"action":"unbind","todo_id":"todo_a","watch_id":"tw_a"}`), deny); err == nil {
		t.Fatal("unbound twice")
	}
	if _, err := r.eng.RunTool(ctx, "sup", json.RawMessage(`{"action":"bind","todo_id":"todo_a","bogus":1}`), deny); err == nil {
		t.Fatal("unknown argument accepted")
	}
}

func TestWakeSourcesRunInOrder(t *testing.T) {
	var ran []string
	ws := WakeSources{
		NewWakeSource("a", func(time.Time) { ran = append(ran, "a") }),
		NewWakeSource("b", func(time.Time) { ran = append(ran, "b") }),
	}
	ws.SweepAll(time.Now())
	if strings.Join(ran, ",") != "a,b" || strings.Join(ws.Names(), ",") != "a,b" || ws[0].Name() != "a" {
		t.Fatalf("ran %v", ran)
	}
	if CheckParkRef("tw_1", &Spec{Kind: "x"}) == nil || CheckParkRef("a b", nil) == nil ||
		CheckParkRef("", &Spec{}) == nil || CheckParkRef("tw_1", nil) != nil {
		t.Fatal("CheckParkRef")
	}
}
