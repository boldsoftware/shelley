package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// The compact_in_place tool lets the agent compact its own context: "index"
// lists the older part of the LLM's current view, "compact" records an
// in-place compaction (collapsing message ranges into notes, trimming tool
// outputs) and the turn continues on the compacted history. While the tool is
// enabled the agent is also nudged with the context size and the index (see
// contextNudger), unless it was enabled mid-conversation (see
// EnableCompactInPlace).

const (
	// defaultCompactNudgeTokens is where the first context nudge fires when
	// ConversationOptions.CompactNudgeTokens is unset.
	defaultCompactNudgeTokens = 200_000
	// compactNudgeStep is the distance between later nudges.
	compactNudgeStep = 50_000
	// compactNudgeHysteresis is how far below a nudge level context must drop
	// (e.g. after compaction) before that level re-arms.
	compactNudgeHysteresis = compactNudgeStep / 2
	targetCollapseTokens   = 20_000
)

// inPlaceCompactor is the claudetool.InPlaceCompactor of the loop of one
// generation.
type inPlaceCompactor struct {
	cm         *ConversationManager
	generation uint64
}

func (c inPlaceCompactor) Index(ctx context.Context) (string, error) {
	return c.cm.contextIndex(ctx)
}

// contextIndex renders the index of the current context.
func (cm *ConversationManager) contextIndex(ctx context.Context) (string, error) {
	items, system, err := cm.loadContext(ctx)
	if err != nil {
		return "", err
	}
	tc := cm.tokenCounter()
	return compactIndex(items, tc.overhead(system, cm.tools()), cm.keepRecentTokens, tc)
}

// Compact ends an idle compaction turn once it compacted or skipped: there
// is nothing to say to the user.
func (c inPlaceCompactor) Compact(ctx context.Context, in claudetool.CompactInPlaceInput) (string, bool, error) {
	text, err := c.cm.compactMidTurn(ctx, c.generation, in)
	return text, err == nil && c.cm.isIdleCompacting(), err
}

// compactMidTurn validates in against the current context and records it.
// The running loop picks up the compacted history before its next request.
func (cm *ConversationManager) compactMidTurn(ctx context.Context, generation uint64, in claudetool.CompactInPlaceInput) (string, error) {
	// Like takeInjectable, this runs in the loop goroutine: hold the lifecycle
	// lock only to validate and record, so a concurrent teardown either sees
	// the record or the record is never made.
	cm.loopLifecycleMu.Lock()
	cm.mu.Lock()
	stale := cm.loopTearingDown || cm.loop == nil || cm.loopGeneration != generation || cm.cancelling
	cm.mu.Unlock()
	if stale {
		cm.loopLifecycleMu.Unlock()
		return "", fmt.Errorf("the conversation is being stopped or rewritten; not compacted")
	}
	items, system, err := cm.loadContext(ctx)
	var c db.InPlaceCompaction
	tc := cm.tokenCounter()
	var overhead int
	if err == nil {
		overhead = tc.overhead(system, cm.tools())
		c, err = buildCompaction(items, cm.keepRecentTokens, tc, in)
	}
	if err == nil && in.Action == "skip" && !cm.isIdleCompacting() {
		cm.loopLifecycleMu.Unlock()
		return "Skipped; context unchanged.", nil
	}
	var after []contextItem
	if err == nil {
		after, err = applyInPlaceCompaction(items, c, cm.conversationID, 0)
	}
	if err == nil {
		// Compaction hides the evidence of compacting: the nudges, and the
		// earlier calls of this tool (this call stays, as a receipt).
		c.HiddenSequenceIDs, c.HiddenToolUseIDs = compactionEvidence(after)
		after, err = applyInPlaceCompaction(items, c, cm.conversationID, 0)
	}
	if err == nil && in.Action == "skip" && len(c.HiddenSequenceIDs)+len(c.HiddenToolUseIDs) == 0 {
		cm.loopLifecycleMu.Unlock()
		return "Nothing to skip: no context nudges or earlier compact_in_place calls in context.", nil
	}
	if in.Action == "skip" {
		// Keep the prompt, and most of the cache with it: dropping the
		// evidence touches only the history since the last nudge or call.
		system = nil
	}
	var compactable int
	if err == nil {
		compactable, err = compactableTokens(after, cm.keepRecentTokens, tc)
	}
	var created []generated.Message
	if err == nil {
		created, err = cm.createInPlaceCompaction(context.WithoutCancel(ctx), c, system)
	}
	if err == nil {
		cm.mu.Lock()
		cm.compactedGeneration = generation
		if cm.idleCompacting {
			cm.idleCompactedAt = compactable
		}
		cm.mu.Unlock()
	}
	cm.loopLifecycleMu.Unlock()
	if err != nil {
		return "", err
	}
	if err := cm.publishCreated(ctx, created...); err != nil {
		return "", err
	}
	if in.Action == "skip" {
		return fmt.Sprintf("Skipped; context ~%d -> ~%d tokens.", overhead+tc.items(items), overhead+tc.items(after)), nil
	}
	return fmt.Sprintf("Compacted: %d collapsed, %d trimmed; context ~%d -> ~%d tokens.",
		len(c.Squishes), len(c.Trims), overhead+tc.items(items), overhead+tc.items(after)), nil
}

var errCompactInPlaceUnavailable = errors.New("compact_in_place is not available in this conversation")

// errCompactInPlaceAlreadyOn ends EnableCompactInPlace's mutation early,
// leaving the loop alone.
var errCompactInPlaceAlreadyOn = errors.New("compact_in_place is already on")

// EnableCompactInPlace turns compact_in_place on in a conversation started
// without it, for the Compact in Place button; the agent is not nudged (see
// DisableCompactNudges). Tool definitions are not in the log: every loop
// builds them from the conversation options. So this updates the options,
// drops the loop so the next turn is built with the tool, and appends a
// marker that says where it appeared. Enabling it twice is a no-op.
//
// It returns errAgentWorking mid-turn: dropping the loop would cut the turn
// short.
func (cm *ConversationManager) EnableCompactInPlace(ctx context.Context) error {
	if cm.role == roleBtwReader {
		// Its loop has a fixed toolset; see ensureLoop.
		return errCompactInPlaceUnavailable
	}
	// Serializes with ApplySettings, which writes back the in-memory
	// options it read.
	cm.modelSettingsMu.Lock()
	defer cm.modelSettingsMu.Unlock()
	var previous ConversationSettings
	err := cm.resetLoopAfter(true, func() error {
		if cm.IsAgentWorking() {
			return errAgentWorking
		}
		conv, err := cm.db.GetConversationByID(ctx, cm.conversationID)
		if err != nil {
			return err
		}
		previous = conversationSettings(*conv)
		opts, changed, err := cm.db.ModifyConversationOptions(ctx, cm.conversationID, func(o *db.ConversationOptions) bool {
			if claudetool.IsToolEnabled(claudetool.CompactInPlaceName, o.ToolOverrides, o.DisableAllTools) {
				return false
			}
			o.ToolOverrides = maps.Clone(orEmpty(o.ToolOverrides))
			o.ToolOverrides[claudetool.CompactInPlaceName] = "on"
			o.DisableCompactNudges = true
			// Its own change: the profile's edits mustn't undo it.
			o.SettingsEdited = o.Profile != ""
			return true
		})
		if err != nil {
			return err
		}
		if !changed {
			return errCompactInPlaceAlreadyOn
		}
		cm.mu.Lock()
		cm.conversationOptions = opts
		cm.mu.Unlock()
		return nil
	})
	if errors.Is(err, errCompactInPlaceAlreadyOn) {
		return nil
	}
	if err != nil {
		return err
	}
	// The tool is on whether or not the marker lands, and a retry would find
	// nothing to do. So don't fail the caller: the cost is a log that doesn't
	// show where the tool appeared.
	if err := cm.recordModelChangeMarker(ctx, ModelChangeUserData{
		ToolsOn:  []string{claudetool.CompactInPlaceName},
		Previous: &previous,
		Text:     "Enabled the compact_in_place tool.",
	}); err != nil {
		cm.logger.Error("compact_in_place enabled, but its marker was not recorded",
			"conversationID", cm.conversationID, "error", err)
	}
	return nil
}

// handleEnableCompactInPlace handles POST
// /conversation/<id>/enable-compact-in-place: in a conversation started
// without compact_in_place, the Compact in Place button enables the tool
// before asking the agent to use it.
func (s *Server) handleEnableCompactInPlace(w http.ResponseWriter, r *http.Request, conversationID string) {
	ctx := r.Context()
	conversation, err := s.db.GetConversationByID(ctx, conversationID)
	if err != nil {
		http.Error(w, "Conversation not found", http.StatusNotFound)
		return
	}
	if conversation.Archived {
		http.Error(w, "conversation is archived", http.StatusConflict)
		return
	}
	// A draft's options still travel with its first send.
	if conversation.IsDraft {
		http.Error(w, "conversation is still a draft", http.StatusConflict)
		return
	}
	userEmail := r.Header.Get("X-ExeDev-Email")
	ctx = contextWithUserEmail(ctx, userEmail)
	manager, err := s.getOrCreateConversationManager(ctx, conversationID, userEmail)
	if err != nil {
		s.internalError(w, "Failed to get conversation manager", err, "conversationID", conversationID)
		return
	}
	if err := manager.EnableCompactInPlace(ctx); err != nil {
		switch {
		case errors.Is(err, errAgentWorking):
			http.Error(w, "Finish or stop the current turn to compact in place", http.StatusConflict)
		case errors.Is(err, errCompactInPlaceUnavailable):
			http.Error(w, err.Error(), http.StatusConflict)
		default:
			s.internalError(w, "Failed to enable compact_in_place", err, "conversationID", conversationID)
		}
		return
	}
	updated, err := s.db.GetConversationByID(ctx, conversationID)
	if err != nil {
		s.internalError(w, "Failed to reload conversation", err, "conversationID", conversationID)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// compactionEvidence returns the context nudges in items, and the
// compact_in_place calls whose results are in items.
func compactionEvidence(items []contextItem) (seqs []int64, toolUseIDs []string) {
	results := map[string]bool{}
	for _, it := range items {
		if it.source == nil {
			continue
		}
		if it.source.UserData != nil {
			var ud struct {
				ContextNudge bool `json:"context_nudge"`
			}
			if json.Unmarshal([]byte(*it.source.UserData), &ud) == nil && ud.ContextNudge {
				seqs = append(seqs, it.from)
			}
		}
		for _, c := range it.message.Content {
			if c.Type == llm.ContentTypeToolResult {
				results[c.ToolUseID] = true
			}
		}
	}
	for _, it := range items {
		for _, c := range it.message.Content {
			if c.Type == llm.ContentTypeToolUse && c.ToolName == claudetool.CompactInPlaceName && results[c.ID] {
				toolUseIDs = append(toolUseIDs, c.ID)
			}
		}
	}
	return seqs, toolUseIDs
}

// buildCompaction turns the agent's request into a record, validating it
// against the compaction view of history and its recent part. It reports
// every problem at once.
func buildCompaction(history []contextItem, keepRecentTokens int, tc tokenCounter, in claudetool.CompactInPlaceInput) (db.InPlaceCompaction, error) {
	var c db.InPlaceCompaction
	if in.Action == "skip" {
		if len(in.Trim) > 0 || len(in.Collapse) > 0 {
			return c, fmt.Errorf("skip compacts nothing: leave out trim and collapse")
		}
		return c, nil
	}
	if len(in.Trim) == 0 && len(in.Collapse) == 0 {
		return c, fmt.Errorf("nothing to compact: give trim and/or collapse, or skip")
	}
	items, err := compactionView(history)
	if err != nil {
		return c, err
	}
	rows, recent := splitRows(items, recentStart(items, keepRecentTokens, tc))
	starts, ends := toolPairBoundaries(history)
	var problems []string
	var trimmed []int
	for _, id := range in.Trim {
		r := indexOfRow(rows, id)
		problem := func(format string, args ...any) {
			problems = append(problems, fmt.Sprintf("trim %s: ", id)+fmt.Sprintf(format, args...))
		}
		switch {
		case r < 0:
			problem("unknown id; use ids from the index")
		case r >= recent:
			problem("in the recent part (from %s on), which is kept as is; select only indexed rows", rowID(rows[recent]))
		case slices.Contains(trimmed, r):
			problem("listed twice")
		case !slices.ContainsFunc(rows[r], func(it contextItem) bool { return hasContent(it.message, llm.ContentTypeToolResult) }):
			problem("has no tool output")
		case len(rowTrims(rows[r])) == 0:
			problem("already trimmed")
		default:
			trimmed = append(trimmed, r)
			c.Trims = append(c.Trims, rowTrims(rows[r])...)
		}
	}

	type span struct{ i, j int }
	var spans []span
	for _, col := range in.Collapse {
		name := fmt.Sprintf("collapse %s-%s", col.From, col.To)
		problem := func(format string, args ...any) {
			problems = append(problems, name+": "+fmt.Sprintf(format, args...))
		}
		i, j := indexOfRow(rows, col.From), indexOfRow(rows, col.To)
		switch {
		case i < 0 || j < 0:
			problem("unknown id; use ids from the index")
			continue
		case j < i:
			problem("from comes after to")
			continue
		}
		parts := splitCollapseRange(rows, recent, i, j, starts, ends)
		if slices.ContainsFunc(parts, func(p collapsePart) bool { return p.keep }) {
			if j >= recent {
				problem("reaches into the recent part (from %s on), which is kept as is; %s", rowID(rows[recent]), collapseSplitPlan(rows, parts))
			} else {
				problem("contains rows that must stay out of collapse; %s", collapseSplitPlan(rows, parts))
			}
			continue
		}
		switch {
		case slices.ContainsFunc(spans, func(s span) bool { return i <= s.j && s.i <= j }):
			problem("overlaps another collapse")
			continue
		}
		// The range is sound; whatever else is wrong with it, it is taken.
		spans = append(spans, span{i, j})
		tokens := 0
		for _, row := range rows[i : j+1] {
			tokens += tc.items(row)
		}
		switch {
		case strings.TrimSpace(col.Note) == "":
			problem("note is empty")
			continue
		case (len(col.Note)+3)/4 >= tokens:
			problem("note is not shorter than the ~%d tokens it replaces (note ~%d tokens)", tokens, (len(col.Note)+3)/4)
			continue
		}
		last := rows[j][len(rows[j])-1]
		c.Squishes = append(c.Squishes, db.CompactionSquish{FromSequenceID: rows[i][0].from, ToSequenceID: last.to, Summary: col.Note})
	}
	switch len(problems) {
	case 0:
	case 1:
		return c, fmt.Errorf("%s. %s", problems[0], compactRetryGuidance)
	default:
		return c, fmt.Errorf("%d problems:\n- %s\n\n%s", len(problems), strings.Join(problems, "\n- "), compactRetryGuidance)
	}
	// Squishes apply in order, each to the view the previous ones left; they
	// are disjoint, so order them as they appear.
	slices.SortFunc(c.Squishes, func(a, b db.CompactionSquish) int { return int(a.FromSequenceID - b.FromSequenceID) })
	return c, nil
}

func collapsibleRow(row []contextItem, starts, ends map[int64]bool) bool {
	if orphanOutput(row) || orphanCall(row) || !starts[row[0].from] || !ends[row[len(row)-1].to] {
		return false
	}
	calls := changeDirToolCalls(row)
	return !slices.ContainsFunc(row, func(it contextItem) bool { return carriesWorkspaceMove(it, calls) })
}

type collapsePart struct {
	from, to int
	keep     bool
}

func splitCollapseRange(rows [][]contextItem, recent, from, to int, starts, ends map[int64]bool) []collapsePart {
	var parts []collapsePart
	for i := from; i <= to; i++ {
		keep := i >= recent || !collapsibleRow(rows[i], starts, ends)
		if len(parts) > 0 && parts[len(parts)-1].keep == keep {
			parts[len(parts)-1].to = i
		} else {
			parts = append(parts, collapsePart{from: i, to: i, keep: keep})
		}
	}
	return parts
}

func collapseSplitPlan(rows [][]contextItem, parts []collapsePart) string {
	var b strings.Builder
	b.WriteString("Auto-split plan (write a fresh note for each chosen compact range; smaller ranges within these are fine):")
	compact := false
	for _, p := range parts {
		action := "compact"
		if p.keep {
			action = "keep"
		} else {
			compact = true
		}
		fmt.Fprintf(&b, "\n  %s {\"from\":%q,\"to\":%q}", action, rowID(rows[p.from]), rowID(rows[p.to]))
	}
	b.WriteString("\nKeep rows out of collapse. Only outputs marked trim in the index may still be explicitly trimmed")
	if !compact {
		b.WriteString("\nNo compactable ranges remain; trim eligible outputs or skip")
	}
	return b.String()
}

// carriesTask reports whether it is a message from the user (or the parent
// agent, or a program the user set up to send it), or a note or summary from
// an earlier compaction. They carry the
// task and its rules, so the index marks them: a note that covers one must
// keep what of it still matters.
func carriesTask(it contextItem) (bool, error) {
	switch {
	case it.source == nil:
		return true, nil
	case it.source.Type != string(db.MessageTypeUser) || isToolResultMessage(it.message):
		return false, nil
	case it.source.UserData == nil:
		return true, nil
	}
	tag, _, err := provenanceTag([]byte(*it.source.UserData))
	if err != nil {
		return false, fmt.Errorf("message %s: %w", itemID(it), err)
	}
	return tag == "" || tag == "parent_message" || tag == "automated_message", nil
}

// splitRows groups items into the index's rows, and returns the index of the
// first row of the recent part. Calls, their results, and any intervening
// messages share an indivisible row.
func splitRows(items []contextItem, recent int) (rows [][]contextItem, recentRow int) {
	_, ends := toolPairBoundaries(items)
	group := func(from, to int) {
		first := from
		for k := from; k < to; k++ {
			if k+1 < to && (!ends[items[k].to] ||
				hasContent(items[k].message, llm.ContentTypeToolUse) && isToolResultMessage(items[k+1].message)) {
				continue
			}
			rows = append(rows, items[first:k+1])
			first = k + 1
		}
	}
	group(0, recent)
	recentRow = len(rows)
	group(recent, len(items))
	return rows, recentRow
}

// rowID names a message, an adjacent exchange, or a larger source span.
func rowID(row []contextItem) string {
	if len(row) > 1 && !(len(row) == 2 && hasContent(row[0].message, llm.ContentTypeToolUse) && isToolResultMessage(row[1].message)) {
		return itemID(row[0]) + ".." + itemID(row[len(row)-1])
	}
	return itemID(row[0])
}

func indexOfRow(rows [][]contextItem, id claudetool.IndexID) int {
	return slices.IndexFunc(rows, func(row []contextItem) bool { return rowID(row) == string(id) })
}

// taskRows reports for each row whether it carries the task (see
// carriesTask), including messages inside a tool exchange.
func taskRows(rows [][]contextItem) ([]bool, error) {
	task := make([]bool, len(rows))
	for i, row := range rows {
		for _, it := range row {
			carries, err := carriesTask(it)
			if err != nil {
				return nil, err
			}
			task[i] = task[i] || carries
		}
	}
	return task, nil
}

// Rows keep calls with their outputs, but a call can lack its output (the
// server stopped while it ran), or an output its call. A range may not start
// at such an output or end at such a call: it would leave the call, or the
// output, behind.
func orphanOutput(row []contextItem) bool {
	return hasContent(row[0].message, llm.ContentTypeToolResult)
}

func orphanCall(row []contextItem) bool {
	return hasContent(row[len(row)-1].message, llm.ContentTypeToolUse)
}

// rowTrims lists the trims of a row's tool outputs not trimmed yet.
func rowTrims(row []contextItem) []db.CompactionTrim {
	var trims []db.CompactionTrim
	calls := changeDirToolCalls(row)
	for _, it := range row {
		for _, c := range it.message.Content {
			if c.Type == llm.ContentTypeToolResult && !isTrimmedOutput(c) && !isChangeDirResult(c, calls) {
				trims = append(trims, db.CompactionTrim{SequenceID: it.from, ToolUseID: c.ToolUseID})
			}
		}
	}
	return trims
}

// isTrimmedOutput reports whether c is a tool output trimmed by an in-place
// compaction: its text is all a placeholder trimmedToolOutputText made.
func isTrimmedOutput(c llm.Content) bool {
	if len(c.ToolResult) != 1 {
		return false
	}
	text := c.ToolResult[0].Text
	var conversationID string
	var seq int64
	_, err := fmt.Sscanf(text, trimmedToolOutputPrefix+": conversation_id %s sequence_id %d]", &conversationID, &seq)
	return err == nil && text == trimmedToolOutputText(conversationID, seq)
}

// compactionView returns history as the agent can compact it: without the
// evidence of compacting (see compactionEvidence), which the compaction
// hides anyway, and without the call now running, which has no output yet.
// Neither moves the recent part while the agent works.
func compactionView(history []contextItem) ([]contextItem, error) {
	seqs, toolUseIDs := compactionEvidence(history)
	view, err := hideItems(slices.Clone(history), seqs, toolUseIDs)
	if err != nil {
		return nil, err
	}
	// Like hideItems, remove only the call: other calls in its message stay,
	// and a message left without a call goes.
	for i := range view {
		content := slices.DeleteFunc(slices.Clone(view[i].message.Content), func(c llm.Content) bool {
			return c.Type == llm.ContentTypeToolUse && c.ToolName == claudetool.CompactInPlaceName
		})
		if len(content) == len(view[i].message.Content) {
			continue
		}
		view[i].message.Content = content
		if !hasContent(view[i].message, llm.ContentTypeToolUse) {
			view[i].message.Content = nil
		}
	}
	return slices.DeleteFunc(view, func(it contextItem) bool { return len(it.message.Content) == 0 }), nil
}

// recentStart returns the index of the first item of the recent part, which
// is kept as is: about keepRecentTokens of the newest history, starting on a
// message that is not a tool result.
func recentStart(items []contextItem, keepRecentTokens int, tc tokenCounter) int {
	msgs := make([]llm.Message, len(items))
	for i, it := range items {
		msgs[i] = it.message
	}
	cut := findPiCutPoint(msgs, keepRecentTokens, tc)
	starts, _ := toolPairBoundaries(items)
	for cut > 0 && !starts[items[cut].from] {
		cut--
	}
	return cut
}

func itemID(it contextItem) string {
	if it.source == nil {
		return it.noteID
	}
	return strconv.FormatInt(it.from, 10)
}

const compactRetryGuidance = `Nothing was compacted; fix only the reported problems and send the whole request again. Preserve existing notes verbatim unless a note itself is invalid or a corrected range changes what it must summarize. Do not shorten notes to fix IDs or ranges.`

const compactIndexGuidance = `Look for dead ends, out-of-date tool outputs (superseded file reads, old
build and test logs), side quests and finished subprojects. Collapse each into
a short note that keeps what still matters: decisions, findings, paths,
commands, ids. Write readable sentences or bullets with normal whitespace.
Keep words, numbers, and units clearly separated. Shorten by dropping obsolete
details, not by removing spaces or joining words.
Trim tool outputs you no longer need. Big tool inputs and
outputs are most of the context, so focus there. Compacting only a little is
fine; when unsure, leave it. Originals stay retrievable by conversation_id and
sequence_id (see the previous-conversations skill).

Then call compact_in_place with action "compact": trim lists ids of rows whose
tool outputs you no longer need; collapse lists {from, to, note} ranges of ids
from the table. Aim for ranges of ~%dk tokens or less. This is a suggestion,
not a hard limit: keep a larger coherent range together when useful.
Never split an indivisible tool exchange. Trim unneeded outputs first.
Leave rows without both start/end flags out of collapse. If they interrupt a
range, use the auto-split plan and write fresh notes for the compact ranges.
Rows marked * include messages from the user or the parent and notes
and summaries from earlier compactions: they carry the task and its rules. A
range may cover them, but its note must keep what of them still matters:
requests, preferences, corrections, open questions.`

// compactIndex renders the index the agent compacts from. While an earlier
// index is still in context (nothing was compacted since, so its ids and rows
// hold), it renders only an update: the rows that left the recent part since.
func compactIndex(history []contextItem, overhead, keepRecentTokens int, tc tokenCounter) (string, error) {
	items, err := compactionView(history)
	if err != nil {
		return "", err
	}
	recent := recentStart(items, keepRecentTokens, tc)
	rows, recentRow := splitRows(items, recent)
	starts, ends := toolPairBoundaries(history)
	listed := 0
	update := false
	if id, ok := earlierIndexRecentPart(history); ok {
		update = true
		if id != "" {
			listed = indexOfRow(rows, claudetool.IndexID(id))
		}
		// An earlier recent part the rows do not have was not from this
		// history: the earlier index does not apply.
		if listed < 0 {
			listed, update = 0, false
		}
	}
	var b strings.Builder
	if update {
		b.WriteString("## Index update\n\n")
	} else {
		b.WriteString("## Index\n\n")
	}
	fmt.Fprintf(&b, "The context is ~%d tokens: ~%d of system prompt and tools, and %d messages of ~%d tokens.\n",
		overhead+tc.items(items), overhead, len(items), tc.items(items))
	if recent == 0 {
		b.WriteString(recentPartAll + "\n")
		return b.String(), nil
	}
	fmt.Fprintf(&b, recentPartLine+"\n",
		itemID(items[recent]), len(items)-recent, tc.items(items[recent:]))
	last := recentRow - 1
	for last >= 0 && !collapsibleRow(rows[last], starts, ends) {
		last--
	}
	if last >= 0 {
		fmt.Fprintf(&b, "The last collapsible row is %s; do not select the protected recent rows.\n", rowID(rows[last]))
	} else {
		b.WriteString("No older rows can be collapsed; outputs marked trim can still be trimmed.\n")
	}
	b.WriteString("\n")
	if update {
		if listed >= recentRow {
			b.WriteString("The latest index above still applies; no rows have left the recent part since.\n")
			return b.String(), nil
		}
		b.WriteString("The latest index above still applies, with its guidance. These rows have left\n" +
			"the recent part since:\n\n```\n")
	} else {
		fmt.Fprintf(&b, compactIndexGuidance, targetCollapseTokens/1000)
		b.WriteString("\n\nOne row per message, oldest first, except that calls, their results, and\n" +
			"intervening messages share one indivisible row. id is the sequence_id\n" +
			"(of the call, for an adjacent pair), first..last for a larger group, or s<n>.<i>\n" +
			"for a note from an earlier compaction. tokens are estimated; `→ N` gives the\n" +
			"tokens of a call's output, or says it is trimmed or missing.\n" +
			"select lists eligible range boundaries (start/end) and outputs to trim.\n" +
			"Copy exact row IDs, not output sequence IDs or IDs from before a compaction.\n" +
			"Every row in a collapse range must be marked start,end; never cross a kept row.\n" +
			"Only trim rows marked trim; already-trimmed outputs need no further work.\n\n```\n")
	}
	task, err := taskRows(rows)
	if err != nil {
		return "", err
	}
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "id\trole\ttokens\tselect\tcontent")
	toolNames := map[string]string{}
	for i, row := range rows[:recentRow] {
		// Earlier rows still name the calls of later outputs.
		description := describeRow(row, toolNames, tc)
		if i < listed {
			continue
		}
		role := "note"
		switch {
		case row[0].source == nil:
		case row[0].message.Role == llm.MessageRoleAssistant:
			role = "assistant"
		default:
			role = "user"
		}
		if task[i] {
			role += "*"
		}
		var eligible []string
		if collapsibleRow(row, starts, ends) {
			eligible = append(eligible, "start", "end")
		}
		if len(rowTrims(row)) > 0 {
			eligible = append(eligible, "trim")
		}
		flags := strings.Join(eligible, ",")
		if flags == "" {
			flags = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\n", rowID(row), role, tc.items(row), flags, description)
	}
	tw.Flush()
	b.WriteString("```\n")
	parts := splitCollapseRange(rows, recentRow, listed, recentRow-1, starts, ends)
	if slices.ContainsFunc(parts, func(p collapsePart) bool { return p.keep }) {
		b.WriteString("\n" + collapseSplitPlan(rows, parts) + "\n")
	}
	return b.String(), nil
}

const (
	recentPartLine = "The recent part, from %s on (%d messages, ~%d tokens), is kept as is and not listed."
	recentPartAll  = "All of it is recent, so nothing can be compacted yet."
)

var recentPartPattern = regexp.MustCompile(`(?m)^The recent part, from (\S+) on `)

// earlierIndexRecentPart finds the latest index in history (in a nudge, or an
// index call's output) and returns the id where its recent part started, ""
// if all of it was recent; it reports false if history has no index. Any
// compaction hides the indexes before it, so the rows it listed are still
// the rows before that id.
func earlierIndexRecentPart(history []contextItem) (string, bool) {
	seqs, toolUseIDs := compactionEvidence(history)
	for i := len(history) - 1; i >= 0; i-- {
		it := history[i]
		var texts []llm.Content
		for _, c := range it.message.Content {
			if c.Type == llm.ContentTypeToolResult && slices.Contains(toolUseIDs, c.ToolUseID) {
				texts = append(texts, c.ToolResult...)
			}
		}
		if it.source != nil && slices.Contains(seqs, it.from) {
			texts = append(texts, it.message.Content...)
		}
		for _, c := range texts {
			if m := recentPartPattern.FindStringSubmatch(c.Text); m != nil {
				return m[1], true
			}
			if strings.Contains(c.Text, "\n"+recentPartAll+"\n") {
				return "", true
			}
		}
	}
	return "", false
}

// describeRow lists a row's blocks for the index, each tool call with the
// size of its output. toolNames maps tool_use ids seen so far to tool names,
// so outputs without their call in the row can be named after it.
func describeRow(row []contextItem, toolNames map[string]string, tc tokenCounter) string {
	if row[0].source == nil {
		return "note " + quoteStart(row[0].note)
	}
	outputs := map[string]string{}
	for _, it := range row {
		for _, c := range it.message.Content {
			if c.Type == llm.ContentTypeToolResult {
				outputs[c.ToolUseID] = "→ trimmed"
				if !isTrimmedOutput(c) {
					outputs[c.ToolUseID] = fmt.Sprintf("→ %d", tc.message(llm.Message{Content: []llm.Content{c}}))
				}
			}
		}
	}
	called := map[string]bool{}
	var parts []string
	for _, it := range row {
		for _, c := range it.message.Content {
			switch c.Type {
			case llm.ContentTypeText:
				if c.MediaType != "" {
					parts = append(parts, "image")
				} else {
					parts = append(parts, "text "+quoteStart(c.Text))
				}
			case llm.ContentTypeThinking, llm.ContentTypeRedactedThinking:
				parts = append(parts, "thinking")
			case llm.ContentTypeToolUse:
				toolNames[c.ID] = c.ToolName
				called[c.ID] = true
				part := c.ToolName
				if in := readableToolInput(c.ToolInput); in != "" {
					part += " " + quoteStart(in)
				}
				if out, ok := outputs[c.ID]; ok {
					part += " " + out
				} else {
					part += " → no output"
				}
				parts = append(parts, part)
			case llm.ContentTypeToolResult:
				if called[c.ToolUseID] {
					continue
				}
				name := toolNames[c.ToolUseID]
				if name == "" {
					name = "tool"
				}
				parts = append(parts, name+" output "+outputs[c.ToolUseID])
			}
		}
	}
	return strings.Join(parts, ", ")
}

// readableToolInput renders a tool call's input the way one would type it:
// the values of its fields in order, strings as they are and other scalars as
// key=value, leaving out empty strings and nested objects and arrays. Input
// that is not an object is shown as it is.
func readableToolInput(input json.RawMessage) string {
	var fields []string
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return string(input)
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return string(input)
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return string(input)
		}
		switch v := v.(type) {
		case string:
			if v != "" {
				fields = append(fields, v)
			}
		case json.Number, bool:
			fields = append(fields, fmt.Sprintf("%s=%v", key, v))
		}
	}
	return strings.Join(fields, " ")
}

// quoteStart quotes the start of s on one line.
func quoteStart(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	const n = 60
	if r := []rune(s); len(r) > n {
		s = string(r[:n]) + "…"
	}
	return `"` + s + `"`
}

// contextNudger tells the agent the context size once it reaches at tokens,
// and again every compactNudgeStep beyond. A loop owns one; its level starts
// at the size the conversation already had, unless a threshold change is
// waiting for its first nudge.
type contextNudger struct {
	mu     sync.Mutex
	at     uint64
	tokens uint64
	level  int
}

func newContextNudger(at int, rows []generated.Message) (*contextNudger, error) {
	if at <= 0 {
		at = defaultCompactNudgeTokens
	}
	n := &contextNudger{at: uint64(at), tokens: lastContextWindowSize(rows)}
	n.level = n.levelOf(n.tokens)
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if row.Type == string(db.MessageTypeInPlaceCompaction) {
			break
		}
		if row.UserData == nil || (row.Type != string(db.MessageTypeUser) && row.Type != string(db.MessageTypeModelChange)) {
			continue
		}
		var ud struct {
			ContextNudge       bool `json:"context_nudge"`
			CompactNudgeTokens int  `json:"compact_nudge_tokens"`
		}
		if err := json.Unmarshal([]byte(*row.UserData), &ud); err != nil {
			return nil, fmt.Errorf("decode context nudge state at %d: %w", row.SequenceID, err)
		}
		if ud.ContextNudge {
			break
		}
		if row.Type == string(db.MessageTypeModelChange) && ud.CompactNudgeTokens > 0 {
			if ud.CompactNudgeTokens == at {
				n.level = -1
			}
			break
		}
	}
	return n, nil
}

func (n *contextNudger) levelOf(tokens uint64) int {
	if tokens < n.at {
		return -1
	}
	return int((tokens - n.at) / compactNudgeStep)
}

// nudgerContextTokens returns the context size used by contextNudger,
// excluding current-turn reasoning tokens (when replayed, they appear in the
// next response's input tokens).
func nudgerContextTokens(usage llm.Usage) uint64 {
	tokens := usage.ContextWindowUsed()
	if usage.ContextWindowTokens == 0 && usage.ReasoningTokens > 0 {
		tokens -= min(usage.ReasoningTokens, usage.OutputTokens)
	}
	return tokens
}

// observe records the context size reported by a model response.
func (n *contextNudger) observe(usage llm.Usage) {
	if usage.IsZero() {
		return
	}
	tokens := nudgerContextTokens(usage)
	n.mu.Lock()
	n.tokens = tokens
	n.mu.Unlock()
}

// take returns the size line of the nudge due now, if any. Dropping well below
// a level (after a compaction) re-arms it, with hysteresis so single-turn
// jitter across the threshold does not fire duplicate nudges.
func (n *contextNudger) take() (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	level := n.levelOf(n.tokens)
	if level > n.level {
		n.level = level
		return fmt.Sprintf("Context is %dk.", (n.tokens+5000)/10000*10), true
	}
	hysteresis := min(compactNudgeHysteresis, n.at/2)
	if rearm := n.levelOf(n.tokens + hysteresis); rearm < n.level {
		n.level = rearm
	}
	return "", false
}

// recordContextNudge records a user message marked context_nudge: size,
// then the index, so the agent can compact without asking for it.
func (cm *ConversationManager) recordContextNudge(ctx context.Context, size string) (llm.Message, error) {
	index, err := cm.contextIndex(ctx)
	if err != nil {
		return llm.Message{}, fmt.Errorf("index for context nudge: %w", err)
	}
	message := llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{
		{Type: llm.ContentTypeText, Text: size},
		{Type: llm.ContentTypeText, Text: index},
	}}
	created, err := cm.db.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID: cm.conversationID,
		Type:           db.MessageTypeUser,
		LLMData:        message,
		UserData:       map[string]any{"context_nudge": true},
		UsageData:      llm.Usage{},
	})
	if err != nil {
		return message, fmt.Errorf("record context nudge: %w", err)
	}
	return message, cm.publishCreated(ctx, *created)
}

// lastContextWindowSize returns the nudger context size reported by the newest
// of rows (one generation's context rows) that carries usage.
func lastContextWindowSize(rows []generated.Message) uint64 {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].UsageData == nil || *rows[i].UsageData == "" {
			continue
		}
		var usage llm.Usage
		if err := json.Unmarshal([]byte(*rows[i].UsageData), &usage); err != nil {
			continue
		}
		if n := nudgerContextTokens(usage); n > 0 {
			return n
		}
	}
	return 0
}

// compactInPlaceRequest is the user message that asks the agent to compact,
// as the web UI's Compact in Place button sends it.
const compactInPlaceRequest = "Compact your context in place."

// CompactRequest is the body of POST /api/conversations/distill-new-generation.
type CompactRequest struct {
	SourceConversationID string `json:"source_conversation_id"`
	// Instructions is optional guidance on what to keep.
	Instructions string `json:"instructions,omitempty"`
}

// handleCompactRequest handles POST /api/conversations/distill-new-generation,
// which the mobile apps call to compact. It asks the agent to compact in
// place, as the web UI's Compact in Place button does: it enables
// compact_in_place if needed and sends compactInPlaceRequest, queued behind a
// running turn. The endpoint once compacted into a new generation; its other
// fields (model, cwd, method) are ignored.
func (s *Server) handleCompactRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req CompactRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	conversation, err := s.db.GetConversationByID(ctx, req.SourceConversationID)
	if err != nil {
		http.Error(w, "Conversation not found", http.StatusNotFound)
		return
	}
	if conversation.Archived || conversation.IsDraft {
		http.Error(w, "conversation is archived or a draft", http.StatusConflict)
		return
	}
	// The instructions are the user's text, as a chat message is.
	if !s.extractMessageSecrets(w, r, conversation.ConversationID, &req.Instructions, false) {
		return
	}
	userEmail := r.Header.Get("X-ExeDev-Email")
	ctx = contextWithUserEmail(ctx, userEmail)
	manager, err := s.getOrCreateConversationManager(ctx, conversation.ConversationID, userEmail)
	if err != nil {
		s.internalError(w, "Failed to get conversation manager", err, "conversationID", conversation.ConversationID)
		return
	}
	manager.mu.Lock()
	opts := manager.conversationOptions
	manager.mu.Unlock()
	if !claudetool.IsToolEnabled(claudetool.CompactInPlaceName, opts.ToolOverrides, opts.DisableAllTools) {
		if err := manager.EnableCompactInPlace(ctx); err != nil {
			switch {
			case errors.Is(err, errAgentWorking):
				http.Error(w, "Finish or stop the current turn to compact in place", http.StatusConflict)
			case errors.Is(err, errCompactInPlaceUnavailable):
				http.Error(w, err.Error(), http.StatusConflict)
			default:
				s.internalError(w, "Failed to enable compact_in_place", err, "conversationID", conversation.ConversationID)
			}
			return
		}
	}

	text := compactInPlaceRequest
	if instructions := strings.TrimSpace(req.Instructions); instructions != "" {
		text += "\n\n" + instructions
	}
	message := llm.UserStringMessage(text)
	modelID := derefString(conversation.Model)
	if modelID == "" {
		modelID = s.effectiveDefaultModel(s.getModelList())
	}
	service, err := s.llmManager.GetService(modelID)
	if err != nil {
		http.Error(w, fmt.Sprintf("unknown model %q: %v", modelID, err), http.StatusBadRequest)
		return
	}
	if manager.IsAgentWorking() {
		err = manager.QueueMessage(ctx, modelID, message)
	} else {
		_, err = manager.AcceptUserMessage(ctx, service, modelID, message)
	}
	if err != nil {
		s.internalError(w, "Failed to send the compaction request", err, "conversationID", conversation.ConversationID)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"status":             "created",
		"conversation_id":    conversation.ConversationID,
		"current_generation": conversation.CurrentGeneration,
	})
}

// compactableTokens estimates the part of history compact_in_place lists:
// what is not evidence of compacting and not in the recent part.
func compactableTokens(history []contextItem, keepRecentTokens int, tc tokenCounter) (int, error) {
	view, err := compactionView(history)
	if err != nil {
		return 0, err
	}
	return tc.items(view[:recentStart(view, keepRecentTokens, tc)]), nil
}
