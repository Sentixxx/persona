package assistant

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// GitHub issues may match legacy bare or qualified numbers in the task's repository (#6507). PRs match delivery
// bindings or persisted stage PRs. An issue can also link through a delivery PR that closes it.

// refsHub is a service whose Inbox is ready, with the twin off: only the deterministic pass links.
func refsHub(t *testing.T) *Service {
	t.Helper()
	s, f := newQuietService(t)
	in := newFakeInbox()
	f.inbox, in.svc = in, s
	if err := s.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

// githubItem is an open item of example/project's number n ("pull" or "issues").
func githubItem(id, kind string, n string) *InboxItem {
	return &InboxItem{ID: id, Source: "github", Kind: "author", Title: "A comment", Last: "c-" + id, UpdatedAt: time.Now(),
		Connector: &InboxConnector{Thread: "example/project#" + n, URL: "https://github.com/example/project/" + kind + "/" + n,
			Tags: []connector.Tag{{Key: "repo", Value: "example/project"}}}}
}

func setNotes(s *Service, id, notes string) {
	s.todos.mu.Lock()
	s.todos.todos[id].Notes = notes
	s.todos.mu.Unlock()
}

func putItems(s *Service, items ...*InboxItem) {
	s.inbox.mu.Lock()
	for _, it := range items {
		s.inbox.items[it.ID] = it
	}
	s.inbox.mu.Unlock()
}

func linkedTo(s *Service, it *InboxItem) string {
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	if it.Agent == nil {
		return ""
	}
	return it.Agent.TodoID
}

func TestInboxTaskRefsBareNumberInTheRepository(t *testing.T) {
	for _, c := range []struct {
		name, notes, kind string
		want              bool
	}{
		{"bare number in a task naming the repository", "Follow example/project's issues: #4914, #4891.", "issues", true},
		{"owner/repo#N", "Follow example/project#4914 until closed.", "issues", true},
		{"bare PR number", "Follow example/project's PRs: #4914, #4891.", "pull", false},
		{"qualified PR number", "Follow example/project#4914 until merged.", "pull", false},
		{"bare number in a task of another repository", "Follow other/thing's issues: #4914.", "issues", false},
		{"bare number with no repository", "Look at #4914 again.", "issues", false},
		{"a URL fragment is no number", "See https://example.com/page#4914 for the log.", "issues", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := refsHub(t)
			task := supervisedTodo(t, s, "Follow up PRs")
			setNotes(s, task.ID, c.notes)
			it := githubItem("github:a", c.kind, "4914")
			putItems(s, it)
			s.handPass(context.Background())
			if got := linkedTo(s, it) == task.ID; got != c.want {
				t.Fatalf("linked=%v, want %v (link %q)", got, c.want, linkedTo(s, it))
			}
			s.handPass(context.Background()) // the repository scope (#6424) keeps what it linked
			if got := linkedTo(s, it) == task.ID; got != c.want {
				t.Fatalf("second pass: linked=%v, want %v", got, c.want)
			}
		})
	}
}

func TestInboxTaskRefsAmbiguousBareNumber(t *testing.T) {
	s := refsHub(t)
	a := supervisedTodo(t, s, "Follow up PRs")
	b := supervisedTodo(t, s, "Review the fix")
	setNotes(s, a.ID, "example/project: #4914")
	setNotes(s, b.ID, "https://github.com/example/project/issues/4914")
	it := githubItem("github:a", "issues", "4914")
	putItems(s, it)
	s.handPass(context.Background())
	if got := linkedTo(s, it); got != "" {
		t.Fatalf("two tasks name it, linked to %q", got)
	}
}

func TestInboxTaskRefsEarlierPRsOfTheTask(t *testing.T) {
	ctx := context.Background()
	s := refsHub(t)
	task := supervisedTodo(t, s, "Ship the change")
	s.setTaskStage(ctx, task.ID, "review", "https://github.com/example/project/pull/5813")
	s.setTaskStage(ctx, task.ID, "review", "https://github.com/example/project/pull/6441")
	if got := todoNow(s, task.ID); got.PRURL != "https://github.com/example/project/pull/6441" || len(got.PRs) != 1 {
		t.Fatalf("PR %q, earlier %v", got.PRURL, got.PRs)
	}
	early, late := githubItem("github:early", "pull", "5813"), githubItem("github:late", "pull", "6441")
	putItems(s, early, late)
	s.handPass(ctx)
	if linkedTo(s, early) != task.ID || linkedTo(s, late) != task.ID {
		t.Fatalf("early %q, late %q, want both %s", linkedTo(s, early), linkedTo(s, late), task.ID)
	}
	// The earlier PRs are kept with the stage: a manager started again still knows them.
	s.reports.mu.Lock()
	kept := s.reports.stages[task.ID].PRs
	s.reports.mu.Unlock()
	if len(kept) != 1 || kept[0] != "https://github.com/example/project/pull/5813" {
		t.Fatalf("kept %v", kept)
	}
}

func TestInboxTaskRefsIssueThroughItsClosingPR(t *testing.T) {
	for _, c := range []struct {
		name, prText string
		want         bool
	}{
		{"Closes #N", "Fixes the idle dot.\n\nCloses #4865\nRefs #4657", true},
		{"fixes owner/repo#N", "fixes example/project#4865", true},
		{"another repository's issue", "Closes other/thing#4865", false},
		{"only mentions it", "Related to #4865", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := refsHub(t)
			task := supervisedTodo(t, s, "Follow up PRs")
			s.setTaskStage(context.Background(), task.ID, "review", "https://github.com/example/project/pull/4891")
			pr := githubItem("github:pr", "pull", "4891")
			pr.Context = c.prText
			now := time.Now()
			pr.DoneAt = &now // a done item still says what it closes
			issue := githubItem("github:issue", "issues", "4865")
			putItems(s, pr, issue)
			s.handPass(context.Background())
			if got := linkedTo(s, issue) == task.ID; got != c.want {
				t.Fatalf("linked=%v, want %v (link %q)", got, c.want, linkedTo(s, issue))
			}
		})
	}
}

func TestInboxTaskRefsKeepKindOffGitHub(t *testing.T) {
	refs := inboxRefs("https://git.example.com/example/project/pull/7 https://github.com/Example/Project/issues/7", false)
	if len(refs) != 2 || refs[0] != "git.example.com/example/project/pull/7" || refs[1] != "github.com/example/project#7" {
		t.Fatalf("refs %v", refs)
	}
	if got := inboxBareRefs("#12, (#13) a#14 x/y#15 https://h/p#16 &#17;"); len(got) != 2 || got[0] != 12 || got[1] != 13 {
		t.Fatalf("bare %v", got)
	}
}

const taskLinkTestBase = "https://github.com/example/project"

func (in inboxTaskLinkInputs) matchItem() inboxMatchItem {
	repo, number := in.scope()
	return in.parseMatch(repo, number)
}

func TestInboxTaskLinkCacheRechecksVisibleClosingPRs(t *testing.T) {
	pr := githubItem("github:fix", "pull", "42")
	book := inboxBook{items: map[string]*InboxItem{pr.ID: pr}}
	book.mu.Lock()
	defer book.mu.Unlock()
	for _, step := range []struct {
		text     string
		excluded bool
		want     []uint64
	}{
		{"Fixes #8", false, nil},
		{"Fixes #7", false, []uint64{42}},
		{"Fixes #7", true, nil},
		{"Fixes #7", false, []uint64{42}},
	} {
		pr.Context = step.text
		closes := book.inboxClosesIndexLocked(func(*InboxItem) bool { return step.excluded })
		if got := closes[githubRef("example/project", 7)]; !slices.Equal(got, step.want) {
			t.Fatalf("%q excluded=%v: got %v, want %v", step.text, step.excluded, got, step.want)
		}
	}
}

type taskLinkFixture struct {
	id       string
	inputs   inboxTaskLinkInputs
	excluded bool
}

func taskLinkGitHub(id, kind, number string) *taskLinkFixture {
	return &taskLinkFixture{id: id, inputs: newInboxTaskLinkInputs("github", "A comment", "", "",
		taskLinkTestBase+"/"+kind+"/"+number, "example/project#"+number,
		[]connectorwire.Tag{{Key: "repo", Value: "example/project"}})}
}

func cachedTaskLinkCloses(cache *inboxTaskLinkCache, items []*taskLinkFixture) map[string][]uint64 {
	closes := map[string][]uint64{}
	for _, it := range items {
		if !it.excluded && strings.Contains(it.inputs.fields.url, "/pull/") {
			cache.lookup(it.id, it.inputs).addClosingIssues(closes)
		}
	}
	return closes
}

// The uncached pass derives every ref again.
func uncachedTaskLinkCloses(items []*taskLinkFixture) map[string][]uint64 {
	closes := map[string][]uint64{}
	for _, it := range items {
		f := it.inputs.fields
		item := InboxItem{Source: f.source, Connector: &InboxConnector{Thread: f.thread, Tags: it.inputs.tags}}
		pr := inboxItemNumber(&item)
		if pr == 0 || it.excluded || !strings.Contains(f.url, "/pull/") {
			continue
		}
		repo := inboxScopeOf(&item).repo
		for _, ref := range projection.InboxClosesRefs(f.title+"\n"+f.preview+"\n"+f.context, repo, pr) {
			if !slices.Contains(closes[ref], pr) {
				closes[ref] = append(closes[ref], pr)
			}
		}
	}
	return closes
}

func TestInboxTaskLinkCacheMatchesUncached(t *testing.T) {
	long := strings.Repeat("Background for the report. ", 160)
	pr := taskLinkGitHub("pull", "pull", "40")
	pr.inputs.fields.title, pr.inputs.fields.preview = "Closes", "#7"
	pr.inputs.fields.context = long + "Fixes #8. Fixes #7. Closes #40. Closes example/other#9. See example/project#12."
	duplicate := taskLinkGitHub("duplicate", "pull", "40")
	duplicate.inputs.fields.context = "Fixes #7."
	excluded := taskLinkGitHub("excluded", "pull", "41")
	excluded.inputs.fields.context, excluded.excluded = "Fixes #9.", true
	issue := taskLinkGitHub("issue", "issues", "7")
	issue.inputs.fields.context = "Closes #11."
	unmatched := taskLinkGitHub("unmatched", "issues", "9")
	mail := &taskLinkFixture{id: "mail", inputs: newInboxTaskLinkInputs("mail", "", "", long+"See "+taskLinkTestBase+"/issues/12.", "", "", nil)}
	chat := &taskLinkFixture{id: "chat", inputs: newInboxTaskLinkInputs("larkcli", "", "", "", taskLinkTestBase+"/pull/40", "", nil)}
	items := []*taskLinkFixture{pr, duplicate, excluded, issue, unmatched, mail, chat}
	wants := []string{"closing-pr", "closing-pr", "excluded-pr", "closing-pr", "", "prose", "closing-pr"}
	idx := newInboxTaskIndex()
	idx.add(Todo{ID: "closing-pr", PRURL: taskLinkTestBase + "/pull/40"}, nil)
	idx.add(Todo{ID: "excluded-pr", PRURL: taskLinkTestBase + "/pull/41"}, nil)
	idx.add(Todo{ID: "prose", Notes: "Follow example/project#12"}, nil)
	wantCloses := map[string][]uint64{"github.com/example/project#7": {40}, "github.com/example/project#8": {40}}
	uncached := uncachedTaskLinkCloses(items)
	if !reflect.DeepEqual(uncached, wantCloses) {
		t.Fatalf("uncached closes = %v, want %v", uncached, wantCloses)
	}
	var cache inboxTaskLinkCache
	for round := range 2 {
		closes := cachedTaskLinkCloses(&cache, items)
		if !reflect.DeepEqual(closes, uncached) {
			t.Fatalf("round %d closes = %v, want %v", round, closes, uncached)
		}
		for i, it := range items {
			if got := idx.match(it.inputs.matchItem(), uncached); got != wants[i] {
				t.Fatalf("uncached match for %s = %q, want %q", it.id, got, wants[i])
			}
			if got := idx.match(cache.lookup(it.id, it.inputs).matchItem(), closes); got != wants[i] {
				t.Errorf("round %d match for %s = %q, want %q", round, it.id, got, wants[i])
			}
		}
	}
}

func TestInboxTaskLinkCacheClosingVisibilityChanges(t *testing.T) {
	pr := taskLinkGitHub("pull", "pull", "40")
	pr.inputs.fields.context = "Fixes #7."
	issue := taskLinkGitHub("issue", "issues", "7")
	idx := newInboxTaskIndex()
	idx.add(Todo{ID: "closing-pr", PRURL: taskLinkTestBase + "/pull/40"}, nil)
	var cache inboxTaskLinkCache
	item := cache.lookup(issue.id, issue.inputs).matchItem()
	for _, step := range []struct {
		excluded bool
		want     string
	}{{true, ""}, {false, "closing-pr"}, {true, ""}} {
		pr.excluded = step.excluded
		closes := cachedTaskLinkCloses(&cache, []*taskLinkFixture{pr, issue})
		if step.excluded && len(closes) != 0 {
			t.Errorf("excluded PR contributed closing issues: %v", closes)
		}
		if got := idx.match(item, closes); got != step.want {
			t.Errorf("excluded=%t: match = %q, want %q", step.excluded, got, step.want)
		}
	}
}

func TestInboxTaskLinkCacheInvalidatesText(t *testing.T) {
	idx := newInboxTaskIndex()
	idx.add(Todo{ID: "first", Notes: "Follow example/project#7"}, nil)
	idx.add(Todo{ID: "second", Notes: "Follow example/project#8"}, nil)
	for _, field := range []struct {
		name string
		get  func(*inboxTaskLinkFields) *string
	}{
		{"Title", func(f *inboxTaskLinkFields) *string { return &f.title }},
		{"Preview", func(f *inboxTaskLinkFields) *string { return &f.preview }},
		{"Context", func(f *inboxTaskLinkFields) *string { return &f.context }},
	} {
		t.Run(field.name, func(t *testing.T) {
			pr := taskLinkGitHub("pull", "pull", "40")
			mail := &taskLinkFixture{id: "mail", inputs: newInboxTaskLinkInputs("mail", "", "", "", "", "", nil)}
			var cache inboxTaskLinkCache
			padding := strings.Repeat("Background. ", 160)
			for _, tc := range []struct{ number, want string }{{"7", "first"}, {"8", "second"}} {
				content := padding + "Fixes " + taskLinkTestBase + "/issues/" + tc.number
				*field.get(&pr.inputs.fields), *field.get(&mail.inputs.fields) = content, content
				closes := cachedTaskLinkCloses(&cache, []*taskLinkFixture{pr, mail})
				want := map[string][]uint64{"github.com/example/project#" + tc.number: {40}}
				if !reflect.DeepEqual(closes, want) {
					t.Errorf("closes = %v, want %v", closes, want)
				}
				if got := idx.match(cache.lookup(mail.id, mail.inputs).matchItem(), closes); got != tc.want {
					t.Errorf("match = %q, want %q", got, tc.want)
				}
			}
		})
	}
}

func TestInboxTaskLinkCacheInvalidatesConnector(t *testing.T) {
	pr := taskLinkGitHub("pull", "pull", "40")
	pr.inputs.fields.context = "Fixes #7. Fixes #40."
	issue := taskLinkGitHub("issue", "issues", "7")
	issue.inputs.fields.url = ""
	items := []*taskLinkFixture{pr, issue}
	idx := newInboxTaskIndex()
	idx.add(Todo{ID: "project", PRURL: taskLinkTestBase + "/pull/40"}, nil)
	idx.add(Todo{ID: "other", PRURL: "https://github.com/example/other/pull/40"}, nil)
	idx.add(Todo{ID: "issue", Notes: taskLinkTestBase + "/issues/8"}, nil)
	var cache inboxTaskLinkCache
	check := func(wantCloses map[string][]uint64, wantIssue, wantPR string) {
		t.Helper()
		closes := cachedTaskLinkCloses(&cache, items)
		if !reflect.DeepEqual(closes, wantCloses) {
			t.Errorf("closes = %v, want %v", closes, wantCloses)
		}
		if got := idx.match(cache.lookup(issue.id, issue.inputs).matchItem(), closes); got != wantIssue {
			t.Errorf("issue match = %q, want %q", got, wantIssue)
		}
		if got := idx.match(cache.lookup(pr.id, pr.inputs).matchItem(), closes); got != wantPR {
			t.Errorf("PR item match = %q, want %q", got, wantPR)
		}
	}
	check(map[string][]uint64{"github.com/example/project#7": {40}}, "project", "project")
	pr.inputs.tags[0].Value, issue.inputs.tags[0].Value = "example/other", "example/other"
	check(map[string][]uint64{"github.com/example/other#7": {40}}, "other", "project")
	pr.inputs.fields.thread = "example/project#7"
	check(map[string][]uint64{"github.com/example/other#40": {7}}, "", "project")
	pr.inputs.fields.url = taskLinkTestBase + "/issues/8"
	check(map[string][]uint64{}, "", "issue")
}

func TestInboxTaskLinkCacheDerivesFromSavedInputs(t *testing.T) {
	pr := taskLinkGitHub("pull", "pull", "40")
	pr.inputs.tags[0].Value = "example/tagged"
	pr.inputs.fields.context = "Fixes #7."
	var cache inboxTaskLinkCache
	entry := cache.lookup(pr.id, pr.inputs)
	// Change the caller's data before the entry first parses match or closing refs.
	pr.inputs.tags[0].Value = "example/other"
	pr.inputs.fields.thread = "example/other#41"
	pr.inputs.fields.url = "https://github.com/example/other/pull/41"
	pr.inputs.fields.context = "Fixes #8."
	if repo, number := entry.repo, entry.number; repo != "example/tagged" || number != 40 {
		t.Errorf("saved scope = (%q, %d), want example/tagged#40", repo, number)
	}
	match := entry.matchItem()
	if match.pr != "github.com/example/project#40" || match.thread != "github.com/example/tagged#40" {
		t.Errorf("match derived from saved inputs = %+v", match)
	}
	if got := entry.closingIssues(); !slices.Equal(got, []string{"github.com/example/tagged#7"}) {
		t.Errorf("closes derived from saved inputs = %v, want example/tagged#7", got)
	}
	if got := entry.inputs.tags[0].Value; got != "example/tagged" {
		t.Errorf("saved tag = %q, want example/tagged", got)
	}
}

func TestInboxTaskLinkCacheRefreshesEqualText(t *testing.T) {
	pr := taskLinkGitHub("pull", "pull", "40")
	pr.inputs.fields.context = strings.Repeat("Background. ", 160) + "Fixes #7."
	var cache inboxTaskLinkCache
	entry := cache.lookup(pr.id, pr.inputs)
	pr.inputs.fields.context = strings.Clone(pr.inputs.fields.context)
	if got := cache.lookup(pr.id, pr.inputs); got != entry {
		t.Fatal("equal text in a new string should reuse the cached entry")
	}
	if unsafe.StringData(entry.inputs.fields.context) != unsafe.StringData(pr.inputs.fields.context) {
		t.Error("the entry kept the previous text buffer")
	}
	pr.inputs.tags[0].Value = "example/other"
	if got := cache.lookup(pr.id, pr.inputs); got == entry {
		t.Error("a hit should retain the owned tag copy")
	}
}

func TestInboxTaskLinkCacheWarmHitAllocations(t *testing.T) {
	padding := strings.Repeat("Background. ", 160)
	pr := taskLinkGitHub("pull", "pull", "40")
	pr.inputs.fields.context = padding + "Fixes #7."
	mail := newInboxTaskLinkInputs("mail", "", "", padding+"See "+taskLinkTestBase+"/issues/7.", "", "", nil)
	var cache inboxTaskLinkCache
	cache.lookup("mail", mail).matchItem()
	cache.lookup(pr.id, pr.inputs).closingIssues()
	if got := testing.AllocsPerRun(100, func() {
		if len(cache.lookup("mail", mail).matchItem().refs) == 0 ||
			len(cache.lookup(pr.id, pr.inputs).closingIssues()) == 0 {
			t.Fatal("warm lookup lost refs")
		}
	}); got != 0 {
		t.Errorf("warm lookup plus ref access allocated %v times, want 0", got)
	}
}

func TestInboxTaskLinkCachePrunesDeletedItems(t *testing.T) {
	var cache inboxTaskLinkCache
	removed, kept := taskLinkGitHub("removed", "pull", "40"), taskLinkGitHub("kept", "issues", "7")
	oldRemoved, oldKept := cache.lookup(removed.id, removed.inputs), cache.lookup(kept.id, kept.inputs)
	cache.prune(func(id string) bool { return id == kept.id })
	if cache.entries[removed.id] != nil || cache.lookup(kept.id, kept.inputs) != oldKept {
		t.Fatal("the pass should evict the deleted item and reuse the surviving entry")
	}
	if got := cache.lookup(removed.id, removed.inputs); got == oldRemoved {
		t.Error("a reinserted item should get a new entry")
	}
}

func BenchmarkInboxTaskLinkPass(b *testing.B) {
	const taskCount, itemCount = 200, 2000
	padding := strings.Repeat("Background for the report. ", 160)
	items := make([]*taskLinkFixture, 0, itemCount)
	for i := range itemCount {
		num := strconv.Itoa(i + 1)
		id := "item-" + num
		issue := strconv.Itoa(itemCount + i + 1)
		if i%4 == 0 {
			pr := taskLinkGitHub(id, "pull", num)
			pr.inputs.fields.context = padding + "Fixes #" + issue + "."
			items = append(items, pr)
		} else {
			inputs := newInboxTaskLinkInputs("mail", "", "", padding+"See "+taskLinkTestBase+"/issues/"+issue+".", "", "", nil)
			items = append(items, &taskLinkFixture{id: id, inputs: inputs})
		}
	}
	idx := newInboxTaskIndex()
	for i := range taskCount {
		num := strconv.Itoa(i + 1)
		idx.add(Todo{ID: "task-" + num, PRURL: taskLinkTestBase + "/pull/" + num, Notes: "Follow " + taskLinkTestBase + "/issues/" + strconv.Itoa(itemCount+i+1)}, nil)
	}

	// Match every fixture. The Inbox pass only matches open items that have no task link.
	benchmark := func(b *testing.B, pass func() int) {
		b.Helper()
		if got := pass(); got != taskCount {
			b.Fatalf("got %d matches, want %d", got, taskCount)
		}
		b.ReportAllocs()
		for b.Loop() {
			if got := pass(); got != taskCount {
				b.Fatalf("got %d matches, want %d", got, taskCount)
			}
		}
	}
	b.Run("uncached", func(b *testing.B) {
		benchmark(b, func() int {
			closes := uncachedTaskLinkCloses(items)
			matches := 0
			for _, it := range items {
				if idx.match(it.inputs.matchItem(), closes) != "" {
					matches++
				}
			}
			return matches
		})
	})
	b.Run("warm_cache", func(b *testing.B) {
		var cache inboxTaskLinkCache
		benchmark(b, func() int {
			closes := cachedTaskLinkCloses(&cache, items)
			matches := 0
			for _, it := range items {
				if idx.match(cache.lookup(it.id, it.inputs).matchItem(), closes) != "" {
					matches++
				}
			}
			return matches
		})
	})
}

func TestInboxTaskIndexReusesMatchItemWithCurrentCloses(t *testing.T) {
	const repo = "example/project"
	const base = "https://github.com/" + repo
	idx := newInboxTaskIndex()
	idx.add(Todo{ID: "first-pr", PRURL: base + "/pull/40"}, nil)
	idx.add(Todo{ID: "second-pr", PRURL: base + "/pull/41"}, nil)
	idx.add(Todo{ID: "prose", Notes: "Follow " + repo + "#8"}, nil)

	pr := newInboxMatchItem("See "+base+"/issues/8", repo, 40, base+"/pull/40/files")
	if got := idx.match(pr, nil); got != "first-pr" {
		t.Errorf("direct PR match = %q, want first-pr", got)
	}
	prose := newInboxMatchItem("See "+repo+"#8", repo, 7, "")
	issue := newInboxMatchItem(base+"/issues/7", repo, 7, base+"/issues/7")
	for _, tc := range []struct {
		closingPR uint64
		want      string
	}{{40, "first-pr"}, {41, "second-pr"}} {
		closes := map[string][]uint64{githubRef(repo, 7): {tc.closingPR}}
		if got := idx.match(prose, closes); got != "prose" {
			t.Errorf("prose match = %q, want prose", got)
		}
		if got := idx.match(issue, closes); got != tc.want {
			t.Errorf("closing PR %d matched %q, want %q", tc.closingPR, got, tc.want)
		}
	}
}
