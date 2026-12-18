package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// transferServer is a test server and its routes.
type transferServer struct {
	*Server
	db  *db.DB
	mux *http.ServeMux
}

func newTransferServer(t *testing.T) transferServer {
	t.Helper()
	s, database, _ := newTestServer(t)
	t.Cleanup(func() { stopActiveConversationLoops(s) })
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	return transferServer{s, database, mux}
}

func (s transferServer) call(method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

// openStream serves path with handler until the test ends and returns its
// frames so far, once it has replayed its snapshot.
func openStream(t *testing.T, path string, handler func(http.ResponseWriter, *http.Request)) func() []StreamResponse {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	w := newResponseRecorderWithClose()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler(w, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx))
	}()
	t.Cleanup(func() {
		w.Close()
		cancel()
		<-done
	})
	frames := func() []StreamResponse { return decodeSSE(w.Snapshot()) }
	waitFor(t, 5*time.Second, func() bool {
		for _, f := range frames() {
			if f.SnapshotComplete {
				return true
			}
		}
		return false
	})
	return frames
}

// newTransferSource makes a conversation to transfer, in an existing
// directory, with settings, tags, messages, and a subagent in a directory
// that won't exist on the target.
func newTransferSource(t *testing.T, source transferServer) (parent, child *generated.Conversation) {
	t.Helper()
	ctx := t.Context()
	cwd, model := t.TempDir(), "predictable"
	parent, err := source.db.CreateConversation(ctx, nil, true, &cwd, &model, db.ConversationOptions{Profile: "Research", ThinkingLevel: "high"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.db.UpdateConversationSlug(ctx, parent.ConversationID, "moving-task", db.NameUser, ""); err != nil {
		t.Fatal(err)
	}
	if parent, err = source.db.UpdateConversationTags(ctx, parent.ConversationID, []string{"travel"}); err != nil {
		t.Fatal(err)
	}
	gone := "/nonexistent/transfer-source"
	if child, err = source.db.CreateSubagentConversation(ctx, "helper", parent.ConversationID, &gone); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{parent.ConversationID, child.ConversationID} {
		params := db.CreateMessageParams{
			ConversationID: id, Type: db.MessageTypeUser,
			LLMData:  llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hello"}}},
			UserData: map[string]string{"text": "hello"}, UserEmail: "me@example.com",
		}
		if _, err := source.db.CreateMessage(ctx, params); err != nil {
			t.Fatal(err)
		}
		addReplies(t, source.db, id)
	}
	if parent, err = source.db.GetConversationByID(ctx, parent.ConversationID); err != nil {
		t.Fatal(err)
	}
	return parent, child
}

func TestTransferConversation(t *testing.T) {
	t.Parallel()
	source, target := newTransferServer(t), newTransferServer(t)
	ctx := t.Context()
	parent, child := newTransferSource(t, source)
	id := parent.ConversationID
	// Its end-of-turn hooks are the source's; they stay behind.
	withoutHooks := parent.ConversationOptions
	if _, err := source.db.RegisterConversationHook(ctx, id, db.ConversationHook{URL: "http://notify.int.exe.xyz/"}); err != nil {
		t.Fatal(err)
	}
	parent, err := source.db.GetConversationByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	export := source.call("GET", "/api/conversation/"+id+"/export", "")
	if export.Code != http.StatusOK {
		t.Fatalf("export: %d %s", export.Code, export.Body.String())
	}
	imported := workspaceResponse[map[string]any](t, target.call("POST", "/api/conversations/import-bundle", export.Body.String()), http.StatusCreated)
	want := map[string]any{"conversation_id": id, "slug": "moving-task", "cwd": *parent.Cwd, "cwd_kept": true}
	if !reflect.DeepEqual(imported, want) {
		t.Fatalf("import: %v want %v", imported, want)
	}

	// The conversation and its subagent arrive as they were, idle and
	// unarchived, but for the subagent's directory, which isn't here, and
	// the hooks.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*generated.Conversation{parent, child} {
		got, err := target.db.GetConversationByID(ctx, c.ConversationID)
		if err != nil {
			t.Fatal(err)
		}
		wantRow := *c
		if c == child {
			wantRow.Cwd = &home
		} else {
			wantRow.ConversationOptions = withoutHooks
		}
		wantRow.CreatedAt, wantRow.UpdatedAt = wantRow.CreatedAt.Truncate(time.Second), wantRow.UpdatedAt.Truncate(time.Second)
		if !reflect.DeepEqual(*got, wantRow) {
			t.Fatalf("imported %s:\n%+v\nwant\n%+v", c.ConversationID, *got, wantRow)
		}
		want, err := source.db.ListMessages(ctx, c.ConversationID)
		if err != nil {
			t.Fatal(err)
		}
		messages, err := target.db.ListMessages(ctx, c.ConversationID)
		if err != nil || len(messages) != len(want) || len(want) < 4 {
			t.Fatalf("messages of %s: %d want %d, %v", c.ConversationID, len(messages), len(want), err)
		}
		for i := range want {
			g, w := messages[i], want[i]
			if g.MessageID != w.MessageID || g.SequenceID != w.SequenceID || !equalImportedLLMData(g.LlmData, w.LlmData) ||
				!reflect.DeepEqual(g.UserData, w.UserData) || !reflect.DeepEqual(g.UserEmail, w.UserEmail) {
				t.Fatalf("message %d of %s: %+v want %+v", i, c.ConversationID, g, w)
			}
		}
	}
	wantAttention(t, target.db, nil, id, child.ConversationID)
	// Its id is taken now.
	if again := target.call("POST", "/api/conversations/import-bundle", export.Body.String()); again.Code != http.StatusConflict {
		t.Fatalf("re-import: %d %s", again.Code, again.Body.String())
	}

	// Marking it moved archives it and tells open clients where it went.
	legacy := openStream(t, "/api/conversation/"+id+"/stream", func(w http.ResponseWriter, r *http.Request) {
		source.handleStreamConversation(w, r, id)
	})
	unified := openStream(t, "/api/stream2?conversation="+id, source.handleStream)
	if w := source.call("POST", "/api/conversation/"+id+"/moved", `{"to":"javascript:alert(1)"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("moved to a script: %d %s", w.Code, w.Body.String())
	}
	to := "https://exe.dev/vm/target/c/" + id
	moved := workspaceResponse[generated.Conversation](t, source.call("POST", "/api/conversation/"+id+"/moved", `{"to":"`+to+`"}`), http.StatusOK)
	if !moved.Archived || moved.MovedTo == nil || *moved.MovedTo != to {
		t.Fatalf("moved: %+v", moved)
	}
	for _, frames := range []func() []StreamResponse{legacy, unified} {
		waitFor(t, 5*time.Second, func() bool {
			for _, f := range frames() {
				if f.ConversationID == id && f.Conversation != nil && f.Conversation.Archived &&
					f.Conversation.MovedTo != nil && *f.Conversation.MovedTo == to {
					return true
				}
			}
			return false
		})
	}
	got := workspaceResponse[StreamResponse](t, source.call("GET", "/api/conversation/"+id, ""), http.StatusOK)
	if got.Conversation == nil || got.Conversation.MovedTo == nil || *got.Conversation.MovedTo != to {
		t.Fatalf("GET after move: %+v", got.Conversation)
	}
	// Unarchiving it here makes it this host's again.
	unarchived := workspaceResponse[generated.Conversation](t, source.call("POST", "/api/conversation/"+id+"/unarchive", ""), http.StatusOK)
	if unarchived.Archived || unarchived.MovedTo != nil {
		t.Fatalf("unarchived: %+v", unarchived)
	}
}

// A conversation with work in flight neither exports nor is marked moved,
// and a bundle that isn't one is refused, importing nothing.
func TestTransferConversationRefused(t *testing.T) {
	t.Parallel()
	source, target := newTransferServer(t), newTransferServer(t)
	parent, child := newTransferSource(t, source)
	id := parent.ConversationID
	refuse := func(s transferServer, method, path, body string, code int, reason string) {
		t.Helper()
		if w := s.call(method, path, body); w.Code != code || !strings.Contains(w.Body.String(), reason) {
			t.Fatalf("%s %s: %d %s, want %d %q", method, path, w.Code, w.Body.String(), code, reason)
		}
	}
	refuse(source, "GET", "/api/conversation/"+child.ConversationID+"/export", "", http.StatusConflict, "can't move")
	refuse(source, "GET", "/api/conversation/no-such-conversation/export", "", http.StatusNotFound, "not found")

	export := source.call("GET", "/api/conversation/"+id+"/export", "")
	if export.Code != http.StatusOK {
		t.Fatalf("export: %d %s", export.Code, export.Body.String())
	}
	var bundle db.ImportedConversation
	if err := json.Unmarshal(export.Body.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	stray := bundle
	stray.Subagents = []db.ImportedConversation{bundle.Subagents[0]}
	other := "another-parent"
	stray.Subagents[0].Conversation.ParentConversationID = &other
	strayBody, err := json.Marshal(stray)
	if err != nil {
		t.Fatal(err)
	}
	refuse(target, "POST", "/api/conversations/import-bundle", string(strayBody), http.StatusBadRequest, "is not "+id+"'s")
	// An id that can't be used here, e.g. one that would add lines to
	// the SSH configuration a VM conversation's id reaches.
	renamed := bundle
	renamed.Subagents = []db.ImportedConversation{bundle.Subagents[0]}
	sub := &renamed.Subagents[0]
	sub.Conversation.ConversationID = "chelper\nMatch all"
	sub.Messages = append([]generated.Message(nil), sub.Messages...)
	for i := range sub.Messages {
		sub.Messages[i].ConversationID = sub.Conversation.ConversationID
	}
	renamedBody, err := json.Marshal(renamed)
	if err != nil {
		t.Fatal(err)
	}
	refuse(target, "POST", "/api/conversations/import-bundle", string(renamedBody), http.StatusBadRequest, "not a single path element of printable UTF-8")
	refuse(target, "POST", "/api/conversations/import-bundle", `{"conversation":{}}`, http.StatusBadRequest, "not a top-level user conversation")
	refuse(target, "POST", "/api/conversations/import-bundle", `[]`, http.StatusBadRequest, "Invalid bundle")
	if _, err := target.db.GetConversationByID(t.Context(), id); err == nil {
		t.Fatal("a refused bundle imported its conversation")
	}

	// A subagent's background job, still running, pins the conversation here.
	job := claudetool.BackgroundJob{ID: "job", ConversationID: child.ConversationID, PID: os.Getpid(), StartTime: 1}
	if err := source.recordBackgroundJob(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	refuse(source, "GET", "/api/conversation/"+id+"/export", "", http.StatusConflict, "can't move")
	refuse(source, "POST", "/api/conversation/"+id+"/moved", `{"to":"https://example.com/c/`+id+`"}`, http.StatusConflict, "can't move")
	if c, err := source.db.GetConversationByID(t.Context(), id); err != nil || c.Archived || c.MovedTo != nil {
		t.Fatalf("refused move changed it: %+v %v", c, err)
	}
}
