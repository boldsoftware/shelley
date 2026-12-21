package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// tailSeed appends rows to a conversation.
type tailSeed struct {
	t        *testing.T
	database *db.DB
	convID   string
}

func (s tailSeed) marker() {
	if _, err := s.database.CreateUsageMessage(s.t.Context(), s.convID, []llm.PurposedUsage{
		{Purpose: "slug", Usage: llm.Usage{InputTokens: 10, Model: "m"}},
	}); err != nil {
		s.t.Fatal(err)
	}
}

func (s tailSeed) user() {
	if _, err := s.database.CreateMessage(s.t.Context(), db.CreateMessageParams{
		ConversationID: s.convID,
		Type:           db.MessageTypeUser,
		LLMData:        llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "q"}}},
	}); err != nil {
		s.t.Fatal(err)
	}
}

func (s tailSeed) agent(tokens uint64) {
	if _, err := s.database.CreateMessage(s.t.Context(), db.CreateMessageParams{
		ConversationID: s.convID,
		Type:           db.MessageTypeAgent,
		LLMData:        llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "a"}}},
		UsageData:      llm.Usage{InputTokens: tokens},
	}); err != nil {
		s.t.Fatal(err)
	}
}

// seedTailConversation makes a conversation whose rows are, by sequence_id:
// 1 slug marker, 2 user, 3 agent (100 tokens), 4 user, 5 slug marker,
// 6 agent (200 tokens), 7 user, 8 agent (300 tokens), 9 user.
func seedTailConversation(t *testing.T, database *db.DB) tailSeed {
	t.Helper()
	conv, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := tailSeed{t, database, conv.ConversationID}
	s.marker()
	s.user()
	s.agent(100)
	s.user()
	s.marker()
	s.agent(200)
	s.user()
	s.agent(300)
	s.user()
	return s
}

func getConversation(t *testing.T, mux *http.ServeMux, convID, query string) (int, StreamResponse, string) {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/conversation/"+convID+"?"+query, nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var resp StreamResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal %q: %v", w.Body.String(), err)
		}
	}
	return w.Code, resp, w.Body.String()
}

func sequenceIDs(messages []APIMessage) []int64 {
	var ids []int64
	for _, m := range messages {
		ids = append(ids, m.SequenceID)
	}
	return ids
}

// TestGetConversationTail: ?tail=N returns the newest N visible messages (an
// invisible marker inside the window rides along), with everything a client
// needs to render from it alone, and ?before_sequence_id=S&tail=N pages back.
func TestGetConversationTail(t *testing.T) {
	t.Parallel()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	convID := seedTailConversation(t, database).convID
	mux, _ := newTestStreamServer(t, database)

	for _, tc := range []struct {
		query     string
		wantSeqs  []int64
		wantOlder bool
		wantMax   int64
		wantCtx   uint64
	}{
		{"tail=3", []int64{7, 8, 9}, true, 9, 300},
		// The window holds no usage; context_window_size still reports
		// the newest usage, as the full response does.
		{"tail=1", []int64{9}, true, 9, 300},
		// Markers inside the window, and down to the next older visible
		// message, ride along.
		{"tail=4", []int64{5, 6, 7, 8, 9}, true, 9, 300},
		{"tail=5", []int64{4, 5, 6, 7, 8, 9}, true, 9, 300},
		{"tail=2000", []int64{1, 2, 3, 4, 5, 6, 7, 8, 9}, false, 9, 300},
		// Pages before S describe history, not the conversation's newest
		// end: no max_sequence_id or context_window_size.
		{"before_sequence_id=6&tail=2", []int64{3, 4, 5}, true, 0, 0},
		// No visible message is older, so neither is a page of markers.
		{"before_sequence_id=3&tail=1", []int64{1, 2}, false, 0, 0},
		{"before_sequence_id=2&tail=5", []int64{1}, false, 0, 0},
		{"before_sequence_id=1&tail=5", nil, false, 0, 0},
		{"tail=5&before_sequence_id=99", []int64{4, 5, 6, 7, 8, 9}, true, 0, 0},
	} {
		t.Run(tc.query, func(t *testing.T) {
			code, resp, body := getConversation(t, mux, convID, tc.query)
			if code != http.StatusOK {
				t.Fatalf("status %d", code)
			}
			if got := sequenceIDs(resp.Messages); !slices.Equal(got, tc.wantSeqs) {
				t.Errorf("sequence ids %v, want %v", got, tc.wantSeqs)
			}
			if resp.HasOlder != tc.wantOlder {
				t.Errorf("has_older %v, want %v", resp.HasOlder, tc.wantOlder)
			}
			if resp.MaxSequenceID != tc.wantMax {
				t.Errorf("max_sequence_id %d, want %d", resp.MaxSequenceID, tc.wantMax)
			}
			if resp.ContextWindowSize != tc.wantCtx {
				t.Errorf("context_window_size %d, want %d", resp.ContextWindowSize, tc.wantCtx)
			}
			if resp.Conversation == nil || resp.Conversation.ConversationID != convID {
				t.Errorf("conversation row %+v, want %s", resp.Conversation, convID)
			}
			// Omitted on the wire rather than zero.
			absent := map[string]bool{"has_older": !tc.wantOlder, "max_sequence_id": tc.wantMax == 0, "context_window_size": tc.wantCtx == 0}
			for key, want := range absent {
				if want && strings.Contains(body, `"`+key+`"`) {
					t.Errorf("%s present in %s", key, body)
				}
			}
		})
	}

	// Paging back from the tail until has_older is false yields exactly the
	// full history, with no holes or overlaps.
	_, full, _ := getConversation(t, mux, convID, "")
	_, page, _ := getConversation(t, mux, convID, "tail=1")
	got := sequenceIDs(page.Messages)
	for range len(full.Messages) {
		if !page.HasOlder {
			break
		}
		_, page, _ = getConversation(t, mux, convID, "tail=1&before_sequence_id="+strconv.FormatInt(got[0], 10))
		got = append(sequenceIDs(page.Messages), got...)
	}
	if want := sequenceIDs(full.Messages); !slices.Equal(got, want) {
		t.Errorf("paged sequence ids %v, want %v", got, want)
	}
	if full.ContextWindowSize != 300 {
		t.Errorf("full context_window_size %d, want 300", full.ContextWindowSize)
	}

	empty, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	code, resp, _ := getConversation(t, mux, empty.ConversationID, "tail=5")
	if code != http.StatusOK || len(resp.Messages) != 0 || resp.HasOlder || resp.Conversation == nil {
		t.Errorf("tail on an empty conversation: %d %+v", code, resp)
	}
}

func TestGetConversationOutlineLabels(t *testing.T) {
	notice := `{"routing":"private routing details","text":"private text"}`
	got := outlineUserData(&notice)
	if got == nil || !strings.Contains(*got, `"routing"`) || strings.Contains(*got, "private") {
		t.Fatalf("expected notice keys without values: %v", got)
	}
	user := `{"Content":[{"Type":2,"Text":"hello"},{"Type":2,"Text":"hidden","Display":{"type":"app_context"}},{"Type":6,"Text":"hidden"}]}`
	label := outlineLLMData(&user, false)
	if label == nil || *label != `{"Content":[{"Type":2,"Text":"hello"},{"Type":6}]}` {
		t.Errorf("expected user text and a tool result stub: %v", label)
	}
	agent := `{"Content":[{"Type":2,"Text":"answer\ue200cite\ue202turn0search1\ue201"}]}`
	label = outlineLLMData(&agent, true)
	if label == nil || *label != `{"Content":[{"Type":2,"Text":"answer"}]}` {
		t.Errorf("expected citation-free label: %v", label)
	}
}

func TestGetConversationOutline(t *testing.T) {
	t.Parallel()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	id := seedTailConversation(t, database).convID
	mux, _ := newTestStreamServer(t, database)
	for _, tc := range []struct {
		id, before string
		status     int
		seqs       []int64
	}{
		{id, "7", 200, []int64{1, 2, 4}},
		{id, "1", 200, nil},
		{id, "-1", 400, nil},
		{"missing", "7", 404, nil},
	} {
		code, resp, body := getConversation(t, mux, tc.id+"/outline", "before_sequence_id="+tc.before)
		if code != tc.status || !slices.Equal(sequenceIDs(resp.Messages), tc.seqs) {
			t.Errorf("outline for %s before %s: %d %s", tc.id, tc.before, code, body)
		}
	}
}

// TestGetConversationTailBadRequests: out-of-range or malformed paging
// parameters, and paging combined with last_sequence_id, are client bugs.
func TestGetConversationTailBadRequests(t *testing.T) {
	t.Parallel()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	convID := seedTailConversation(t, database).convID
	mux, _ := newTestStreamServer(t, database)

	for _, query := range []string{
		"tail=0",
		"tail=-1",
		"tail=2001",
		"tail=abc",
		"tail=%zz",
		"tail=5&before_sequence_id=%zz",
		"tail=",
		"tail=2&before_sequence_id=",
		"tail=2&last_sequence_id=",
		"before_sequence_id=3",
		"before_sequence_id=abc&tail=2",
		"before_sequence_id=-1&tail=2",
		"tail=2&last_sequence_id=1",
		"before_sequence_id=3&tail=2&last_sequence_id=1",
	} {
		if code, _, _ := getConversation(t, mux, convID, query); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", query, code)
		}
	}
	if code, _, _ := getConversation(t, mux, "missing", "tail=5"); code != http.StatusNotFound {
		t.Errorf("tail on a missing conversation: status %d, want 404", code)
	}
}

// TestGetConversationTailContextWindowSize: a tail's context_window_size is
// the latest generation's newest usage, as the full response's is, even when
// that usage precedes the page; usage from an earlier generation doesn't
// count.
func TestGetConversationTailContextWindowSize(t *testing.T) {
	t.Parallel()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	seed := seedTailConversation(t, database)
	mux, _ := newTestStreamServer(t, database)

	check := func(want uint64) {
		t.Helper()
		for _, query := range []string{"", "tail=1", "tail=10"} {
			if _, resp, _ := getConversation(t, mux, seed.convID, query); resp.ContextWindowSize != want {
				t.Errorf("?%s: context_window_size %d, want %d", query, resp.ContextWindowSize, want)
			}
		}
	}
	check(300)
	if err := database.QueriesTx(t.Context(), func(q *generated.Queries) error {
		_, err := q.IncrementConversationGeneration(t.Context(), seed.convID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seed.user()
	seed.user()
	check(0)
	seed.agent(50)
	seed.user()
	check(50)
}
