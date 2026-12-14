package server

import (
	"strings"
	"testing"

	"shelley.exe.dev/db"
	"shelley.exe.dev/llm"
)

// Dialogue is found however many tool rows bury it: a long agentic turn can
// have hundreds of tool calls between the request and the reply.
func TestLiveContextDigsPastToolRows(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	conv, err := e.database.CreateConversation(t.Context(), nil, false, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := conv.ConversationID
	// Collected and written in one transaction: a commit per row made
	// inserting the ~2000 rows most of this test's time.
	var rows []db.CreateMessageParams
	add := func(typ db.MessageType, content llm.Content, final bool) {
		role := llm.MessageRoleUser
		if typ == db.MessageTypeAgent {
			role = llm.MessageRoleAssistant
		}
		rows = append(rows, db.CreateMessageParams{ConversationID: id, Type: typ, LLMData: llm.Message{Role: role, Content: []llm.Content{content}, EndOfTurn: final}})
	}
	for i := range 8 {
		add(db.MessageTypeUser, llm.StringContent("request "+string(rune('a'+i))), false)
		for range 120 {
			add(db.MessageTypeAgent, llm.Content{Type: llm.ContentTypeToolUse, ID: "t", ToolName: "bash"}, false)
			add(db.MessageTypeUser, llm.Content{Type: llm.ContentTypeToolResult, ToolUseID: "t", ToolResult: []llm.Content{llm.StringContent("noise")}}, false)
		}
		add(db.MessageTypeAgent, llm.StringContent("reply "+string(rune('a'+i))), true)
	}
	if _, err := e.database.CreateMessages(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	items, lastSeq, err := e.s.liveContext(t.Context(), id, false)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range items {
		got = append(got, item.Content[0].Text)
	}
	if want := "request f|reply f|request g|reply g|request h|reply h"; strings.Join(got, "|") != want {
		t.Errorf("context = %q, want %q", strings.Join(got, "|"), want)
	}
	if lastSeq != 8*242 {
		t.Errorf("lastSeq = %d, want the last row", lastSeq)
	}

	rows = nil
	add(db.MessageTypeUser, llm.StringContent("Compare the builds."), false)
	add(db.MessageTypeAgent, llm.StringContent("The control passed too."), false)
	add(db.MessageTypeAgent, llm.Content{Type: llm.ContentTypeThinking, Thinking: "PRIVATE"}, false)
	if _, err := e.database.CreateMessages(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	items, _, err = e.s.liveContext(t.Context(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	expectEqual(t, "latest public note on joining", items[len(items)-1].Content[0].Text, "The control passed too.")
	rows = nil
	add(db.MessageTypeUser, llm.StringContent("Try the union case."), false)
	if _, err := e.database.CreateMessages(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	items, _, err = e.s.liveContext(t.Context(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Content[0].Text == "The control passed too." {
			t.Fatal("replayed progress from before the new request")
		}
	}
}

// liveChatConversation is a conversation with message_user on. user, agent
// and reply collect rows; history writes them and reads Live's history.
type liveChatConversation struct {
	t    *testing.T
	e    *liveMessageEnv
	id   string
	rows []db.CreateMessageParams
}

func newLiveChatConversation(t *testing.T) *liveChatConversation {
	e := newLiveMessageEnv(t)
	conv, err := e.database.CreateConversation(t.Context(), nil, false, nil, nil, db.ConversationOptions{ToolOverrides: map[string]string{"message_user": "on"}})
	if err != nil {
		t.Fatal(err)
	}
	return &liveChatConversation{t: t, e: e, id: conv.ConversationID}
}

func (c *liveChatConversation) user(content ...llm.Content) {
	c.rows = append(c.rows, db.CreateMessageParams{ConversationID: c.id, Type: db.MessageTypeUser, LLMData: llm.Message{Role: llm.MessageRoleUser, Content: content}})
}

func (c *liveChatConversation) agent(final bool, content ...llm.Content) {
	c.rows = append(c.rows, db.CreateMessageParams{ConversationID: c.id, Type: db.MessageTypeAgent, LLMData: llm.Message{Role: llm.MessageRoleAssistant, Content: content, EndOfTurn: final}})
}

// reply is a message_user call answered by its result, and the empty
// end-of-turn marker a turn-ending call adds.
func (c *liveChatConversation) reply(id, input string, final bool) {
	c.agent(false, messageUserCall(id, input))
	c.user(toolResult(id, false, nil))
	if final {
		c.rows = append(c.rows, db.CreateMessageParams{ConversationID: c.id, Type: db.MessageTypeAgent, LLMData: llm.Message{Role: llm.MessageRoleAssistant, EndOfTurn: true, ExcludedFromContext: true}, ExcludedFromContext: true})
	}
}

// history writes the collected rows and is Live's startup history.
func (c *liveChatConversation) history(includeProgress bool) []string {
	c.t.Helper()
	if _, err := c.e.database.CreateMessages(c.t.Context(), c.rows); err != nil {
		c.t.Fatal(err)
	}
	c.rows = nil
	items, _, err := c.e.s.liveContext(c.t.Context(), c.id, includeProgress)
	if err != nil {
		c.t.Fatal(err)
	}
	var got []string
	for _, item := range items {
		got = append(got, item.Role+": "+item.Content[0].Text)
	}
	return got
}

func TestLiveContextMessageUserReplies(t *testing.T) {
	t.Parallel()
	c := newLiveChatConversation(t)
	c.user(llm.StringContent("Run the tests"))
	c.agent(false, llm.StringContent("Hidden aside."))
	c.reply("m1", `{"text":"Halfway there."}`, false)
	c.agent(false, llm.StringContent("Hidden summary."), messageUserCall("m2", `{"text":"The tests pass.","end_turn":true}`))
	c.user(toolResult("m2", false, nil))
	expectEqual(t, "history", c.history(false), []string{"user: Run the tests", "assistant: Halfway there.", "assistant: The tests pass."})
}

func TestLiveContextHidesAgentTextFromProgress(t *testing.T) {
	t.Parallel()
	c := newLiveChatConversation(t)
	c.user(llm.StringContent("Run the tests"))
	c.reply("m1", `{"text":"The tests pass.","end_turn":true}`, true)
	c.user(llm.StringContent("Now lint it"))
	c.agent(false, llm.StringContent("Hidden progress."))
	expectEqual(t, "history while working", c.history(true), []string{"user: Run the tests", "assistant: The tests pass.", "user: Now lint it"})
	c.reply("m2", `{"text":"Linting now."}`, false)
	c.agent(false, llm.StringContent("More hidden progress."))
	expectEqual(t, "history after a mid-turn reply", c.history(true), []string{"user: Run the tests", "assistant: The tests pass.", "user: Now lint it", "assistant: Linting now."})
}

// The reply's result row is the oldest of the newest page; its call row is
// on the next.
func TestLiveContextPairsAReplyAcrossPages(t *testing.T) {
	t.Parallel()
	c := newLiveChatConversation(t)
	c.user(llm.StringContent("Run the tests"))
	c.reply("m", `{"text":"Running them now."}`, false)
	c.agent(false, llm.StringContent("Hidden progress."))
	for range (liveContextPageRows - 2) / 2 {
		c.agent(false, llm.Content{Type: llm.ContentTypeToolUse, ID: "b", ToolName: "bash"})
		c.user(toolResult("b", false, nil))
	}
	if len(c.rows) != liveContextPageRows+2 {
		t.Fatalf("%d rows", len(c.rows))
	}
	expectEqual(t, "history", c.history(false), []string{"user: Run the tests", "assistant: Running them now."})
}
