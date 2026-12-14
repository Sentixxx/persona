package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type coldHighlightStructure struct {
	events []highlightEvent
}

// highlightEvent captures only the compact structural metadata needed to classify a turn without retaining bodies.
type highlightEvent struct {
	id        string
	seq       int
	role      string
	kind      string
	toolUseID string
	toolName  string
	isError   bool
	queued    bool
	wake      bool
	narration bool

	isUserBlock     bool
	userPresent     bool
	ignore          bool
	otherExchange   bool
	origin          string
	supervisionUser bool

	isSupervisionSource    bool
	isSupervisionUserLevel bool
	errorMark              bool
	interruptedMark        bool
	hasDelivery            bool
	foldEditPaths          []string
	toolEditPaths          []string
	isApplyPatch           bool
	isSendUserFile         bool
	isDecisionTool         bool
	isDecisionUnanswered   bool
	supervisionTool        string
	taskReviewVerdict      string
	taskReviewUserCheck    bool
	taskReviewBackground   bool
	supervisionFinishVis   string
	isReportDoneWithPR     bool
	hasVisibleReply        bool
	isInterruptNotice      bool
}

var (
	highlightEditTools = map[string]bool{
		"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true,
	}
	highlightDecisionTools = map[string]bool{
		"AskUserQuestion": true,
		"ExitPlanMode":    true,
		"ask_user":        true,
		"task_plan":       true,
	}
	highlightSendFileTools = map[string]bool{
		"SendUserFile":   true,
		"send_user_file": true,
	}
	replyDeliveryExts = map[string]bool{
		// Video
		"mp4": true, "m4v": true, "mov": true, "webm": true, "mkv": true,
		// Audio
		"mp3": true, "m4a": true, "aac": true, "wav": true, "flac": true, "ogg": true, "opus": true,
		// Image
		"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true, "heic": true, "svg": true,
		// Documents
		"pdf": true, "docx": true, "doc": true, "pptx": true, "ppt": true,
		"xlsx": true, "xls": true, "rtf": true, "csv": true, "ipynb": true,
		"html": true, "zip": true, "key": true, "pages": true, "numbers": true,
	}
)

// UserInputPositionsWithHighlights classifies turns from full items with deterministic marks and non-user origins.
// pendingToolUseIDs and starredItemIDs are supplied per request so caches remain stateless.
func UserInputPositionsWithHighlights(items []proto.Item, metaOnly bool, pendingToolUseIDs, starredItemIDs []string) []proto.UserInputPosition {
	events := make([]highlightEvent, 0, len(items))
	for _, it := range items {
		events = append(events, extractHighlightEvent(it))
	}
	out := classifyHighlightEvents(events, pendingToolUseIDs, starredItemIDs)
	if metaOnly || len(out) == 0 {
		return out
	}
	refs := make([]proto.UserInputRef, len(out))
	for i, pos := range out {
		refs[i] = pos.Ref()
	}
	previews := UserInputPreviewsForWithHighlights(items, refs)
	byRef := make(map[proto.UserInputRef]proto.UserInputPosition, len(previews))
	for _, p := range previews {
		byRef[p.Ref()] = p
	}
	for i := range out {
		if p, ok := byRef[out[i].Ref()]; ok {
			out[i].Preview = p.Preview
			out[i].Answer = p.Answer
			out[i].Attachments = p.Attachments
		}
	}
	return out
}

// UserInputPreviewsForWithHighlights projects excerpts for explicitly requested positions, including
// visible non-user turns that appeared in a highlights=1 index.
func UserInputPreviewsForWithHighlights(items []proto.Item, positions []proto.UserInputRef) []proto.UserInputPosition {
	if len(positions) == 0 {
		return []proto.UserInputPosition{}
	}
	selected := make(map[proto.UserInputRef]bool, len(positions))
	for _, pos := range positions {
		selected[pos] = true
	}
	order := inputGroups(items, func(pos proto.UserInputRef) bool { return selected[pos] })
	out := make([]proto.UserInputPosition, 0, len(positions))
	end := len(items)
	for i := len(order) - 1; i >= 0; i-- {
		g := &order[i]
		ref := g.position.Ref()
		switch {
		case g.present && !g.excluded:
			if selected[ref] {
				g.position.Answer = inputIndexAnswer(items[g.start+1 : end])
				if g.hasBody {
					g.position.Attachments = 0
				}
				out = append(out, g.position)
			}
			end = g.start
		case g.otherExchange:
			if selected[ref] {
				g.position.Preview = nonUserTurnPreview(items[g.start])
				g.position.Answer = inputIndexAnswer(items[g.start+1 : end])
				out = append(out, g.position)
			}
			end = g.start
		}
	}
	slices.Reverse(out)
	return out
}

func nonUserTurnPreview(it proto.Item) string {
	if source := prompts.ItemSource(it); source != nil {
		if title := strings.TrimSpace(source.Title); title != "" {
			return inputIndexPreview(title)
		}
	}
	in := it.Injected
	if in == nil && it.Kind == proto.KindText && it.ClientMsgID == "" && it.From == "" {
		in = prompts.ParseInjected(it.Text)
	}
	if in != nil {
		if title := strings.TrimSpace(in.Title); title != "" {
			return inputIndexPreview(title)
		}
	}
	if it.Botmux != nil {
		if text := strings.TrimSpace(it.Botmux.Text); text != "" {
			return inputIndexPreview(text)
		}
	}
	body, _ := inputIndexText(it.Text)
	body, _ = inputIndexBody(body)
	return inputIndexPreview(body)
}

// CompactUserInputsWithHighlights returns the compact index plus deterministic turn highlights,
// scanning any cold prefix into a dedicated lightweight structure without loading old bodies into the page cache.
func (f *File) CompactUserInputsWithHighlights(ctx context.Context, before int, pendingToolUseIDs, starredItemIDs []string) (proto.UserInputIndex, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ensureColdHighlightStructure(ctx); err != nil {
		return proto.UserInputIndex{}, err
	}
	warm := f.items[:f.before(before)]
	var events []highlightEvent
	if f.coldHighlights != nil {
		events = make([]highlightEvent, 0, len(f.coldHighlights.events)+len(warm))
		for _, ev := range f.coldHighlights.events {
			if ev.seq > f.base || (before > 0 && ev.seq >= before) {
				break
			}
			if !f.tree.hidden[uuidOf(ev.id)] {
				events = append(events, ev)
			}
		}
	} else {
		events = make([]highlightEvent, 0, len(warm))
	}
	for _, it := range warm {
		events = append(events, extractHighlightEvent(it))
	}
	positions := classifyHighlightEvents(events, pendingToolUseIDs, starredItemIDs)
	return proto.UserInputIndex{Total: len(positions), Inputs: positions, History: f.history()}, nil
}

// UserInputsWithHighlights reads complete history (including cold windows) and returns full excerpts plus highlights.
func (f *File) UserInputsWithHighlights(ctx context.Context, before int, pendingToolUseIDs, starredItemIDs []string) (proto.UserInputIndex, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.base > 0 {
		if err := ctx.Err(); err != nil {
			return proto.UserInputIndex{}, err
		}
		if f.loadOlder() == 0 {
			return proto.UserInputIndex{}, errors.New("user input history is incomplete")
		}
	}
	if err := ctx.Err(); err != nil {
		return proto.UserInputIndex{}, err
	}
	positions := UserInputPositionsWithHighlights(f.items[:f.before(before)], false, pendingToolUseIDs, starredItemIDs)
	return proto.UserInputIndex{Total: len(positions), Inputs: positions, History: f.history()}, nil
}

// ensureColdHighlightStructure scans lines 1..f.base once on demand when highlights=1 is requested.
// It keeps only compact per-item highlight events and never fills the transcript page cache. Callers hold f.mu.
func (f *File) ensureColdHighlightStructure(ctx context.Context) error {
	if err := ctx.Err(); err != nil || f.base == 0 || f.coldHighlights != nil {
		return err
	}
	fh, err := f.openNavigationFile()
	if err != nil {
		return err
	}
	defer fh.Close()
	prefix := &coldHighlightStructure{}
	needTree := f.coldInputs == nil
	var tree *branchTree
	if needTree {
		tree = f.freshTree()
	}
	meta := Meta{Sidechain: f.meta.Sidechain, Codex: f.win.codex}
	if err := readNavigationLines(ctx, fh, f.win, 1, f.base, func(seq int, line []byte) {
		items := navigationHighlightLine(seq, line, &meta)
		if needTree {
			if tl := meta.tree; tl.uuid != "" && !tl.sidechain && !meta.Sidechain && !meta.Codex {
				tree.add(tl.rec(items))
			}
		}
		meta.tree = treeLine{}
		for _, it := range items {
			prefix.events = append(prefix.events, extractHighlightEvent(it))
		}
	}); err != nil {
		return err
	}
	if needTree {
		if f.tree != nil {
			for _, rec := range f.tree.recs {
				tree.add(rec)
			}
		}
		f.items = withoutLines(f.items, tree.hidden)
		f.tree = tree
	}
	f.coldHighlights = prefix
	return nil
}

// navigationHighlightLine parses lines that can affect turn classification or branch topology while
// skipping non-item housekeeping records (progress, snapshots, summaries).
func navigationHighlightLine(seq int, line []byte, meta *Meta) []proto.Item {
	if len(bytes.TrimSpace(line)) == 0 {
		return nil
	}
	if meta.Codex {
		return ParseLine(seq, line, meta)
	}
	var h struct {
		Type        string `json:"type"`
		Subtype     string `json:"subtype"`
		UUID        string `json:"uuid"`
		ParentUUID  string `json:"parentUuid"`
		IsSidechain bool   `json:"isSidechain"`
	}
	if unmarshalLine(line, &h) != nil {
		return nil
	}
	switch h.Type {
	case "user", "assistant", "system", "attachment":
		return ParseLine(seq, line, meta)
	default:
		if h.UUID != "" {
			meta.tree = treeLine{uuid: h.UUID, parent: h.ParentUUID, sidechain: h.IsSidechain}
		}
		return nil
	}
}

func extractHighlightEvent(it proto.Item) highlightEvent {
	ev := highlightEvent{
		id:              it.ID,
		seq:             it.Seq,
		role:            it.Role,
		kind:            it.Kind,
		toolUseID:       it.ToolUseID,
		toolName:        it.ToolName,
		isError:         it.IsError,
		queued:          it.Queued,
		wake:            it.Wake,
		narration:       it.Narration,
		supervisionUser: it.SupervisionUser || (it.Fold != nil && it.Fold.SupervisionUser),
	}

	source := prompts.ItemSource(it)
	in := it.Injected
	if in == nil && (source == nil || source.Kind == proto.SourceFollowup) && it.ClientMsgID == "" &&
		it.Kind == proto.KindText && it.From == "" {
		in = prompts.ParseInjected(it.Text)
	}
	if source != nil && source.Kind == proto.SourceSupervision {
		ev.isSupervisionSource = true
	}
	if in != nil && in.State == "supervise" && in.Level == "user" {
		ev.isSupervisionUserLevel = true
	}

	if it.Role == "user" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) && it.ToolUseID == "" {
		ev.isUserBlock = true
		ev.ignore, ev.otherExchange = inputIndexOrigin(it)
		isLoop := false
		if it.Kind == proto.KindImage {
			ev.userPresent = true
		} else if !ev.ignore {
			body, present := inputIndexText(it.Text)
			if strings.Contains(body, "/loop") {
				body, _ = inputIndexBody(body)
			}
			if strings.HasPrefix(body, "/loop") {
				ev.ignore = true
				ev.otherExchange = ev.otherExchange || !it.Queued
				isLoop = true
			} else {
				ev.userPresent = present
			}
		}
		if ev.ignore {
			ev.origin = turnOriginOf(it, source, in, isLoop)
		}
	}

	// Task notice failures / interrupts (on injected user/system messages).
	if in != nil && in.Kind == "task_notice" {
		switch in.State {
		case "failed":
			ev.errorMark = true
		case "interrupted":
			ev.interruptedMark = true
		}
	}

	// Turn-level errors and interrupts (never tool_result.is_error or fold.errors).
	switch it.Kind {
	case proto.KindNotice:
		switch {
		case isInterruptNoticeText(it.Text) && it.Task == nil:
			ev.interruptedMark = true
			ev.isInterruptNotice = true
		case it.ModelRefusal != nil:
			ev.errorMark = true
		case it.Task != nil:
			switch it.Task.Status {
			case "failed":
				ev.errorMark = true
			case "interrupted":
				ev.interruptedMark = true
			}
		case it.IsError || (strings.HasPrefix(it.Text, APIErrorPrefix) && !strings.HasSuffix(it.Text, APIRetrying)):
			ev.errorMark = true
		}
	case proto.KindText:
		if it.Role == "assistant" && !it.Narration {
			if it.IsError || assistantwire.CutOff(it.Text) {
				ev.errorMark = true
			}
			if !it.CodexHeartbeatQuiet && strings.TrimSpace(it.Text) != "" && (it.FullSize > 0 || !ReplyPlaceholder(it.Text)) {
				ev.hasVisibleReply = true
			}
			if hasReplyDeliveryPath(it.Text) {
				ev.hasDelivery = true
			}
		}
	case proto.KindImage:
		if it.Role == "assistant" {
			ev.hasDelivery = true
		}
	case proto.KindVisualization:
		ev.hasDelivery = true
	case proto.KindFold:
		if it.Fold != nil {
			for _, ch := range it.Fold.Changes {
				if p := strings.TrimSpace(ch.Path); p != "" {
					ev.foldEditPaths = append(ev.foldEditPaths, path.Clean(p))
				}
			}
			if len(it.Fold.Images) > 0 || len(it.Fold.ToolViews) > 0 {
				ev.hasDelivery = true
			}
		}
	case proto.KindToolUse:
		extractToolUseHighlight(&ev, it)
	case proto.KindToolResult:
		extractToolResultHighlight(&ev, it)
	}
	if len(it.ToolViews) > 0 {
		ev.hasDelivery = true
	}
	return ev
}

func extractToolUseHighlight(ev *highlightEvent, it proto.Item) {
	canon := compat.CanonicalMCPToolName(it.ToolName)
	base := bareToolName(canon)
	ev.supervisionTool = supervisionToolName(it.ToolName)
	if highlightDecisionTools[canon] || (isPersonaMCPTool(canon) && highlightDecisionTools[base]) {
		ev.isDecisionTool = true
	}
	if highlightSendFileTools[canon] || (isPersonaMCPTool(canon) && highlightSendFileTools[base]) {
		ev.isSendUserFile = true
	}
	if highlightEditTools[it.ToolName] {
		var in map[string]any
		if json.Unmarshal(it.ToolInput, &in) == nil {
			if file := editPath(in); file != "" {
				ev.toolEditPaths = []string{file}
			}
		}
	} else if it.ToolName == "apply_patch" {
		ev.isApplyPatch = true
		ev.toolEditPaths = applyPatchPaths(it.ToolInput)
	}
	if ev.supervisionTool == "task_review" {
		var input struct {
			Verdict   string `json:"verdict"`
			UserCheck bool   `json:"user_check"`
		}
		if json.Unmarshal(it.ToolInput, &input) == nil {
			ev.taskReviewVerdict = input.Verdict
			ev.taskReviewUserCheck = input.UserCheck
		}
	}
	if base == "report_to_supervisor" && (canon == "report_to_supervisor" || isPersonaMCPTool(canon)) {
		var input struct {
			Kind       string `json:"kind"`
			DeliveryPR string `json:"delivery_pr"`
		}
		if json.Unmarshal(it.ToolInput, &input) == nil && input.Kind == "done" && strings.TrimSpace(input.DeliveryPR) != "" {
			ev.isReportDoneWithPR = true
		}
	}
}

func extractToolResultHighlight(ev *highlightEvent, it proto.Item) {
	if it.IsError {
		return
	}
	cleaned := strings.TrimSpace(StripToolResultTimestampHeaders(it.Text))
	if cleaned == "" {
		return
	}
	if strings.HasPrefix(cleaned, "{") {
		var obj struct {
			Visibility string `json:"visibility"`
			Background bool   `json:"background"`
			Dismiss    bool   `json:"dismiss"`
			Reason     string `json:"reason"`
			Status     string `json:"status"`
			Cancelled  bool   `json:"cancelled"`
		}
		if json.Unmarshal([]byte(cleaned), &obj) == nil {
			ev.supervisionFinishVis = obj.Visibility
			ev.taskReviewBackground = obj.Background
			if obj.Cancelled ||
				(obj.Dismiss && isUnansweredDismissReason(obj.Reason)) ||
				isUnansweredDismissReason(obj.Status) {
				ev.isDecisionUnanswered = true
			}
			return
		}
	}
	lower := strings.ToLower(cleaned)
	if strings.Contains(lower, "withdrawn") || strings.Contains(lower, "expired without answer") || strings.Contains(lower, "cleared before answer") {
		ev.isDecisionUnanswered = true
	}
}

func isUnansweredDismissReason(reason string) bool {
	switch reason {
	case proto.DismissedWithdrawn, proto.DismissedCleared, proto.DismissedExpired, "cancelled":
		return true
	}
	return false
}

func isPersonaMCPTool(canon string) bool {
	return strings.HasPrefix(canon, "mcp__persona__") || strings.HasPrefix(canon, "mcp__persona_")
}

func bareToolName(canon string) string {
	if i := strings.LastIndex(canon, "__"); i >= 0 {
		return canon[i+2:]
	}
	return canon
}

func turnOriginOf(it proto.Item, source *proto.MessageSource, in *proto.Injected, isLoop bool) string {
	if isLoop {
		return proto.OriginScheduledTask
	}
	if source != nil {
		switch source.Kind {
		case proto.SourceSupervision:
			return proto.OriginSupervision
		case proto.SourcePatrol, proto.SourceFollowup, proto.SourceScheduledTask:
			return proto.OriginScheduledTask
		case proto.SourceConversation, proto.SourceSideConversation:
			return proto.OriginConversation
		case proto.SourceExtension:
			return proto.OriginExtension
		case proto.SourceNotice, proto.SourceMeeting:
			return proto.OriginSystem
		}
	}
	if in != nil {
		switch {
		case in.State == "supervise":
			return proto.OriginSupervision
		case in.Kind == "followup":
			return proto.OriginScheduledTask
		case in.Kind == "extension_event":
			return proto.OriginExtension
		case in.Kind == "task_notice", in.Kind == "system":
			return proto.OriginSystem
		}
	}
	if it.From != "" {
		return proto.OriginConversation
	}
	if it.Botmux != nil && (it.Botmux.Kind == proto.BotmuxTrigger || it.Botmux.SenderType == proto.BotmuxSenderBot) {
		return proto.OriginExtension
	}
	return proto.OriginSystem
}

func isInterruptNoticeText(text string) bool {
	// i18n-ignore: canonical transcript interrupt markers across hub locales
	return text == InterruptedNotice || text == "Interrupted" || text == "中断しました"
}

func applyPatchPaths(raw json.RawMessage) []string {
	var in map[string]any
	var patchText string
	if json.Unmarshal(raw, &in) == nil {
		if file := editPath(in); file != "" {
			return []string{file}
		}
		for _, k := range []string{"patch", "input", "diff", "content"} {
			if s, ok := in[k].(string); ok && s != "" {
				patchText = s
				break
			}
		}
	} else {
		_ = json.Unmarshal(raw, &patchText)
	}
	if patchText == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for line := range strings.SplitSeq(patchText, "\n") {
		line = strings.TrimSpace(line)
		var file string
		for _, prefix := range []string{"*** Update File:", "*** Add File:", "*** Delete File:", "*** Move to:"} {
			if rest, ok := strings.CutPrefix(line, prefix); ok {
				file = strings.TrimSpace(rest)
				break
			}
		}
		if file != "" {
			cleaned := path.Clean(file)
			if !seen[cleaned] {
				seen[cleaned] = true
				out = append(out, cleaned)
			}
		}
	}
	return out
}

// hasReplyDeliveryPath mirrors web/src/lib/turns.ts replyPaths: detects explicit absolute (/… or ~/…)
// media or document paths mentioned in an assistant answer, ignoring URLs and code files.
func hasReplyDeliveryPath(text string) bool {
	if !strings.Contains(text, "/") || !strings.Contains(text, ".") {
		return false
	}
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '/' && runes[i] != '~' {
			continue
		}
		if runes[i] == '~' && (i+1 >= len(runes) || runes[i+1] != '/') {
			continue
		}
		if runes[i] == '/' && i+1 < len(runes) && runes[i+1] == '/' {
			continue
		}
		if i > 0 && !isReplyPathStartBoundary(runes[i-1]) {
			continue
		}
		end := i
		for end < len(runes) && !isReplyPathStopRune(runes[end]) {
			end++
		}
		token := strings.TrimRight(string(runes[i:end]), ".,:;!?")
		if dot := strings.LastIndexByte(token, '.'); dot > 0 && dot < len(token)-1 {
			ext := strings.ToLower(token[dot+1:])
			if replyDeliveryExts[ext] {
				return true
			}
		}
		i = end
	}
	return false
}

func isReplyPathStartBoundary(r rune) bool {
	// i18n-ignore: match CJK/ASCII punctuation boundaries around reply paths (mirrors web/src/lib/turns.ts replyPaths)
	return unicode.IsSpace(r) || strings.ContainsRune("`'\"(（「:：", r)
}

func isReplyPathStopRune(r rune) bool {
	// i18n-ignore: match CJK/ASCII path stop delimiters (mirrors web/src/lib/turns.ts replyPaths)
	return unicode.IsSpace(r) || strings.ContainsRune("`'\"()（）<>「」，。；！？", r)
}

type highlightGroup struct {
	position      proto.UserInputPosition
	start         int
	present       bool
	excluded      bool
	otherExchange bool
	origin        string
}

func classifyHighlightEvents(events []highlightEvent, pendingToolUseIDs, starredItemIDs []string) []proto.UserInputPosition {
	if len(events) == 0 {
		return []proto.UserInputPosition{}
	}
	pendingSet := make(map[string]bool, len(pendingToolUseIDs))
	for _, id := range pendingToolUseIDs {
		if id != "" {
			pendingSet[id] = true
		}
	}
	starredSet := make(map[string]bool, len(starredItemIDs))
	for _, id := range starredItemIDs {
		if id != "" {
			starredSet[id] = true
		}
	}

	byStem := map[string]int{}
	var order []highlightGroup
	for i, ev := range events {
		if !ev.isUserBlock {
			continue
		}
		stem := inputStem(ev.id)
		at, found := byStem[stem]
		if !found {
			at = len(order)
			byStem[stem] = at
			order = append(order, highlightGroup{
				start:    i,
				position: proto.UserInputPosition{ID: ev.id, Seq: ev.seq},
			})
		}
		g := &order[at]
		g.excluded = g.excluded || ev.ignore
		g.otherExchange = g.otherExchange || ev.otherExchange
		g.present = g.present || ev.userPresent
		if g.origin == "" && ev.origin != "" {
			g.origin = ev.origin
		}
	}

	out := make([]proto.UserInputPosition, 0, len(order))
	end := len(events)
	for i := len(order) - 1; i >= 0; i-- {
		g := &order[i]
		genuine := g.present && !g.excluded
		nonUser := g.excluded && g.otherExchange
		if !genuine && !nonUser {
			continue
		}
		turnEnd := end
		for k := g.start + 1; k < end; k++ {
			if events[k].wake {
				turnEnd = k
				break
			}
		}
		turn := events[g.start:turnEnd]
		origin := ""
		if nonUser {
			origin = g.origin
			if origin == "" {
				origin = proto.OriginSystem
			}
		}
		marks, changedFiles, include := evaluateTurnHighlights(turn, origin, pendingSet, starredSet)
		if genuine || include {
			pos := g.position
			if len(marks) > 0 {
				pos.Marks = marks
			}
			if nonUser {
				pos.Origin = origin
			}
			if changedFiles > 0 {
				pos.ChangedFiles = changedFiles
			}
			out = append(out, pos)
		}
		end = g.start
	}
	slices.Reverse(out)
	return out
}

func evaluateTurnHighlights(turn []highlightEvent, origin string, pendingSet, starredSet map[string]bool) (marks []string, changedFiles int, includeNonUser bool) {
	uses := make(map[string]highlightEvent)
	results := make(map[string]highlightEvent)
	for _, ev := range turn {
		if ev.kind == proto.KindToolUse && ev.toolUseID != "" {
			uses[ev.toolUseID] = ev
		} else if ev.kind == proto.KindToolResult && ev.toolUseID != "" {
			results[ev.toolUseID] = ev
		}
	}

	edited := map[string]bool{}
	var (
		hasNeedsYou        bool
		hasError           bool
		hasInterrupted     bool
		hasStarred         bool
		hasDecision        bool
		hasDelivered       bool
		promoted           bool
		silentFinish       bool
		hasInterruptNotice bool
		hasVisibleReply    bool
	)

	for _, ev := range turn {
		if len(starredSet) > 0 && starredSet[ev.id] {
			hasStarred = true
		}
		if ev.kind == proto.KindToolUse && ev.toolUseID != "" && pendingSet[ev.toolUseID] {
			hasNeedsYou = true
		}
		if ev.errorMark {
			hasError = true
		}
		if ev.interruptedMark {
			hasInterrupted = true
		}
		if ev.isInterruptNotice {
			hasInterruptNotice = true
		}
		if ev.supervisionUser || ev.isSupervisionUserLevel {
			promoted = true
		}
		if ev.hasVisibleReply {
			hasVisibleReply = true
		}
		if ev.hasDelivery {
			hasDelivered = true
		}
		for _, p := range ev.foldEditPaths {
			edited[p] = true
		}
	}

	for id, use := range uses {
		res, hasRes := results[id]
		if !hasRes || res.isError {
			continue
		}
		if use.isDecisionTool && !res.isDecisionUnanswered {
			hasDecision = true
		}
		if use.isSendUserFile {
			hasDelivered = true
		}
		if len(use.toolEditPaths) > 0 {
			for _, p := range use.toolEditPaths {
				edited[p] = true
			}
			hasDelivered = true
		} else if use.isApplyPatch {
			hasDelivered = true
		}
		if use.isReportDoneWithPR {
			hasDelivered = true
		}
		switch use.supervisionTool {
		case "notify_user":
			promoted = true
			hasDelivered = true
		case "ask_user":
			promoted = true
			if !res.isDecisionUnanswered {
				hasDecision = true
			}
		case "supervision_finish":
			switch res.supervisionFinishVis {
			case "user":
				promoted = true
			case "silent":
				silentFinish = true
			}
		case "task_review":
			internalAccepted := use.taskReviewVerdict == "accepted" && !use.taskReviewUserCheck && res.taskReviewBackground
			if !internalAccepted {
				switch use.taskReviewVerdict {
				case "accepted":
					promoted = true
					hasDelivered = true
				case "needs_user":
					promoted = true
					hasDecision = true
				}
			}
		}
	}

	if len(edited) > 0 {
		hasDelivered = true
		changedFiles = len(edited)
	}

	var raw []string
	if hasNeedsYou {
		raw = append(raw, proto.MarkNeedsYou)
	}
	if hasError {
		raw = append(raw, proto.MarkError)
	}
	if hasInterrupted {
		raw = append(raw, proto.MarkInterrupted)
	}
	if hasStarred {
		raw = append(raw, proto.MarkStarred)
	}
	if hasDecision {
		raw = append(raw, proto.MarkDecision)
	}
	if hasDelivered {
		raw = append(raw, proto.MarkDelivered)
	}
	marks = proto.MergeHighlightMarks(nil, raw...)

	if origin == "" {
		return marks, changedFiles, true
	}
	// Non-user turn visibility gate (Open Question 1 = Option A):
	// Exclude silently folded supervision rounds and routine background rounds that produce no visible highlight.
	completedSilent := len(turn) > 0 && turn[0].isSupervisionSource && !promoted && !hasInterruptNotice && silentFinish
	if completedSilent || len(marks) == 0 {
		return nil, 0, false
	}
	if origin == proto.OriginSupervision {
		includeNonUser = promoted || hasNeedsYou || hasError || hasInterrupted || hasStarred
		if !includeNonUser {
			return nil, 0, false
		}
		return marks, changedFiles, true
	}
	// Scheduled tasks, conversation relays, extensions, and system turns:
	// Include when waiting on the user, errored/interrupted, starred, had a decision, or delivered visibly.
	includeNonUser = hasNeedsYou || hasError || hasInterrupted || hasStarred || hasDecision || (hasDelivered && (promoted || hasVisibleReply))
	if !includeNonUser {
		return nil, 0, false
	}
	return marks, changedFiles, true
}

// CompactHighlightIndex accumulates compact highlight events from disjoint, time-ordered
// pages in either chronological or reverse-chronological order (such as backward before_seq
// pagination on legacy runtimes). It discards message bodies, images, and tool outputs
// immediately upon Add and classifies turns with the exact same rules as
// UserInputPositionsWithHighlights.
type CompactHighlightIndex struct {
	pendingIDs        []string
	starredIDs        []string
	pendingSet        map[string]bool
	starredSet        map[string]bool
	events            []highlightEvent
	pruned            map[int]bool
	relevantToolUses  map[string]bool
	irrelevantToolUse map[string]bool
	orphanResults     map[string][]int
}

// NewCompactHighlightIndex initializes a streaming highlight accumulator for meta_only=1&highlights=1.
func NewCompactHighlightIndex(pendingToolUseIDs, starredItemIDs []string) *CompactHighlightIndex {
	c := &CompactHighlightIndex{
		pendingIDs:        slices.Clone(pendingToolUseIDs),
		starredIDs:        slices.Clone(starredItemIDs),
		relevantToolUses:  make(map[string]bool),
		irrelevantToolUse: make(map[string]bool),
	}
	if len(pendingToolUseIDs) > 0 {
		c.pendingSet = make(map[string]bool, len(pendingToolUseIDs))
		for _, id := range pendingToolUseIDs {
			if id != "" {
				c.pendingSet[id] = true
			}
		}
	}
	if len(starredItemIDs) > 0 {
		c.starredSet = make(map[string]bool, len(starredItemIDs))
		for _, id := range starredItemIDs {
			if id != "" {
				c.starredSet[id] = true
			}
		}
	}
	return c
}

func (c *CompactHighlightIndex) pruneIndex(idx int) {
	ev := c.events[idx]
	starred := len(c.starredSet) > 0 && c.starredSet[ev.id]
	if starred || ev.wake || ev.supervisionUser || ev.isSupervisionUserLevel {
		c.events[idx] = highlightEvent{
			id:                     ev.id,
			seq:                    ev.seq,
			wake:                   ev.wake,
			supervisionUser:        ev.supervisionUser,
			isSupervisionUserLevel: ev.isSupervisionUserLevel,
		}
		return
	}
	c.events[idx] = highlightEvent{}
	if c.pruned == nil {
		c.pruned = make(map[int]bool)
	}
	c.pruned[idx] = true
}

func isRelevantHighlightTool(ev highlightEvent) bool {
	return ev.isDecisionTool || slices.Contains(supervisionTools, ev.supervisionTool)
}

// Add ingests one page of items (in ascending Seq order) and immediately extracts compact
// highlight events without retaining item bodies or tool outputs.
func (c *CompactHighlightIndex) Add(items []proto.Item) {
	if len(items) == 0 {
		return
	}
	if c.relevantToolUses == nil {
		c.relevantToolUses = make(map[string]bool)
	}
	if c.irrelevantToolUse == nil {
		c.irrelevantToolUse = make(map[string]bool)
	}
	for _, it := range items {
		if it.Kind != proto.KindToolUse || it.ToolUseID == "" {
			continue
		}
		var useEv highlightEvent
		extractToolUseHighlight(&useEv, it)
		if isRelevantHighlightTool(useEv) {
			c.relevantToolUses[it.ToolUseID] = true
			delete(c.irrelevantToolUse, it.ToolUseID)
			delete(c.orphanResults, it.ToolUseID)
		} else if !c.relevantToolUses[it.ToolUseID] {
			c.irrelevantToolUse[it.ToolUseID] = true
			if idxs, ok := c.orphanResults[it.ToolUseID]; ok {
				for _, idx := range idxs {
					c.pruneIndex(idx)
				}
				delete(c.orphanResults, it.ToolUseID)
			}
		}
	}

	for _, it := range items {
		starred := len(c.starredSet) > 0 && c.starredSet[it.ID]
		// Skip parsing text for tool results whose tool_use is already known irrelevant.
		if it.Kind == proto.KindToolResult && it.ToolUseID != "" && c.irrelevantToolUse[it.ToolUseID] {
			supUser := it.SupervisionUser || (it.Fold != nil && it.Fold.SupervisionUser)
			supUserLevel := it.Injected != nil && it.Injected.State == "supervise" && it.Injected.Level == "user"
			if starred || it.Wake || supUser || supUserLevel {
				c.events = append(c.events, highlightEvent{
					id:                     it.ID,
					seq:                    it.Seq,
					wake:                   it.Wake,
					supervisionUser:        supUser,
					isSupervisionUserLevel: supUserLevel,
				})
			}
			continue
		}
		ev := extractHighlightEvent(it)
		promoted := ev.supervisionUser || ev.isSupervisionUserLevel
		if ev.isUserBlock {
			c.events = append(c.events, ev)
			continue
		}
		switch ev.kind {
		case proto.KindToolUse:
			pending := ev.toolUseID != "" && len(c.pendingSet) > 0 && c.pendingSet[ev.toolUseID]
			if isRelevantHighlightTool(ev) || pending {
				c.events = append(c.events, ev)
			} else if starred || ev.wake || promoted {
				c.events = append(c.events, highlightEvent{
					id:                     ev.id,
					seq:                    ev.seq,
					wake:                   ev.wake,
					supervisionUser:        ev.supervisionUser,
					isSupervisionUserLevel: ev.isSupervisionUserLevel,
				})
			}
		case proto.KindToolResult:
			if ev.toolUseID != "" && !c.irrelevantToolUse[ev.toolUseID] {
				idx := len(c.events)
				c.events = append(c.events, ev)
				if !c.relevantToolUses[ev.toolUseID] {
					if c.orphanResults == nil {
						c.orphanResults = make(map[string][]int)
					}
					c.orphanResults[ev.toolUseID] = append(c.orphanResults[ev.toolUseID], idx)
				}
			} else if starred || ev.wake || promoted {
				c.events = append(c.events, highlightEvent{
					id:                     ev.id,
					seq:                    ev.seq,
					wake:                   ev.wake,
					supervisionUser:        ev.supervisionUser,
					isSupervisionUserLevel: ev.isSupervisionUserLevel,
				})
			}
		default:
			if starred || ev.wake || promoted {
				c.events = append(c.events, highlightEvent{
					id:                     ev.id,
					seq:                    ev.seq,
					wake:                   ev.wake,
					supervisionUser:        ev.supervisionUser,
					isSupervisionUserLevel: ev.isSupervisionUserLevel,
				})
			}
		}
	}
}

// EventCount returns the number of currently retained compact highlight events (excluding pruned tombstones).
func (c *CompactHighlightIndex) EventCount() int {
	return len(c.events) - len(c.pruned)
}

// Index finalizes any unresolved orphan tool results, orders all retained events stably by Seq,
// and computes the exact UserInputIndex with deterministic highlight marks.
func (c *CompactHighlightIndex) Index(history string) proto.UserInputIndex {
	for id, idxs := range c.orphanResults {
		for _, idx := range idxs {
			c.pruneIndex(idx)
		}
		delete(c.orphanResults, id)
	}
	events := make([]highlightEvent, 0, len(c.events)-len(c.pruned))
	for i, ev := range c.events {
		if !c.pruned[i] {
			events = append(events, ev)
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].seq < events[j].seq })
	positions := classifyHighlightEvents(events, c.pendingIDs, c.starredIDs)
	if positions == nil {
		positions = []proto.UserInputPosition{}
	}
	return proto.UserInputIndex{Total: len(positions), Inputs: positions, History: history}
}
