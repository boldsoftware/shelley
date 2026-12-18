package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// Import strips executable view backends and may reorder JSON keys.
func equalImportedLLMData(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	decode := func(s string) (any, error) {
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		var value any
		err := d.Decode(&value)
		return value, err
	}
	x, err := decode(*a)
	y, otherErr := decode(*b)
	return err == nil && otherErr == nil && reflect.DeepEqual(x, y)
}

// importedMessages is how many messages newImportSource gives each conversation.
const importedMessages = 6

// addReplies adds the messages that mark a conversation New when they arrive
// live: a visible agent reply, an error, and a delivered message_user call.
func addReplies(t *testing.T, d *db.DB, id string) {
	t.Helper()
	addAgentReply(t, d, id, db.MessageTypeAgent, "an answer")
	addAgentReply(t, d, id, db.MessageTypeError, "a failure")
	addMessageUserDelivery(t, d, id, "call-"+id)
}

func addAgentReply(t *testing.T, d *db.DB, id string, typ db.MessageType, text string) {
	t.Helper()
	msg := llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{Type: llm.ContentTypeText, Text: text}}}
	if _, err := d.CreateMessage(t.Context(), db.CreateMessageParams{ConversationID: id, Type: typ, LLMData: msg}); err != nil {
		t.Fatal(err)
	}
}

func addMessageUserDelivery(t *testing.T, d *db.DB, id, callID string) {
	t.Helper()
	call := llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{Type: llm.ContentTypeToolUse, ID: callID, ToolName: "message_user"}}}
	result := llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeToolResult, ToolUseID: callID}}}
	if _, err := d.CreateMessage(t.Context(), db.CreateMessageParams{ConversationID: id, Type: db.MessageTypeAgent, LLMData: call}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateMessage(t.Context(), db.CreateMessageParams{ConversationID: id, Type: db.MessageTypeTool, LLMData: result}); err != nil {
		t.Fatal(err)
	}
}

// wantAttention fails unless exactly the conversations in marked have a reply mark.
func wantAttention(t *testing.T, d *db.DB, marked map[string]bool, ids ...string) {
	t.Helper()
	got, err := d.ConversationAttention(t.Context(), ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, ok := got[id]; ok != marked[id] {
			t.Fatalf("attention of %s: marked=%v, want %v", id, ok, marked[id])
		}
	}
}

// newImportSource creates another Shelley's database at path, with a
// conversation, its subagent, and their messages, the first one texted and
// the last ones replies that would mark a live conversation New.
func newImportSource(t *testing.T, path string) (source *db.DB, parent, child *generated.Conversation) {
	t.Helper()
	ctx := t.Context()
	source, err := db.New(db.Config{DSN: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { source.Close() })
	if err := source.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	cwd, model := "/tmp/play", "predictable"
	parent, err = source.CreateConversation(ctx, nil, true, &cwd, &model, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.UpdateConversationSlug(ctx, parent.ConversationID, "a-long-original-task-slug", db.NameUser, ""); err != nil {
		t.Fatal(err)
	}
	child, err = source.CreateSubagentConversation(ctx, "helper", parent.ConversationID, &cwd)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{parent.ConversationID, child.ConversationID} {
		for i, text := range []string{"hello", "world"} {
			params := db.CreateMessageParams{
				ConversationID: id, Type: db.MessageTypeUser,
				LLMData:  llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: text}}},
				UserData: map[string]string{"text": text}, UserEmail: "me@example.com",
			}
			if i == 0 {
				params.ExternalMessageID = "texted-" + id
			}
			if _, err := source.CreateMessage(ctx, params); err != nil {
				t.Fatal(err)
			}
		}
		addReplies(t, source, id)
	}
	return source, parent, child
}

func importBody(path, project, id string) string {
	body, err := json.Marshal(map[string]any{"source_db": path, "project": project, "conversations": []map[string]string{{"id": id, "title": "short title"}}})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// renamedImportSource makes another Shelley's database, like
// newImportSource's, whose conversation and subagent have the ids parent
// and child, which this Shelley wouldn't have made: it imports them so.
func renamedImportSource(t *testing.T, parent, child string) (path string) {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	orig, p, _ := newImportSource(t, filepath.Join(dir, "orig.db"))
	orig.Close()
	imps, err := db.ReadConversationsForImport(ctx, filepath.Join(dir, "orig.db"), []string{p.ConversationID})
	if err != nil {
		t.Fatal(err)
	}
	imp := imps[0]
	rename := func(c *db.ImportedConversation, id string) {
		c.Conversation.ConversationID = id
		for i := range c.Messages {
			c.Messages[i].ConversationID = id
		}
	}
	rename(&imp, parent)
	rename(&imp.Subagents[0], child)
	imp.Subagents[0].Conversation.ParentConversationID = &parent
	path = filepath.Join(dir, "source.db")
	source, err := db.New(db.Config{DSN: path})
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if err := source.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := source.CreateProject(ctx, db.Project{Name: "imported"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := source.ImportConversations(ctx, "imported", []db.ImportConversation{{Conversation: imp}}); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestImportConversations(t *testing.T) {
	t.Parallel()
	s, database, project, ssh, _ := newSharedVMProject(t)
	ctx := context.Background()

	path := filepath.Join(t.TempDir(), "source.db")
	source, parent, child := newImportSource(t, path)
	want, err := source.ListMessages(ctx, parent.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	source.Close()

	body := importBody(path, project, parent.ConversationID)
	workspaceResponse[map[string]any](t, workspaceAPI(s, "POST", "/api/conversations/import", body), 201)
	waitForActions(t, s)

	got, err := database.ListMessages(ctx, parent.ConversationID)
	if err != nil || len(got) != len(want) {
		t.Fatalf("messages: %d want %d, %v", len(got), len(want), err)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.MessageID != w.MessageID || g.SequenceID != w.SequenceID || !reflect.DeepEqual(g.UserData, w.UserData) ||
			!equalImportedLLMData(g.LlmData, w.LlmData) || !reflect.DeepEqual(g.UserEmail, w.UserEmail) ||
			!g.CreatedAt.Equal(w.CreatedAt.Truncate(1e9)) {
			t.Fatalf("message %d: %+v want %+v", i, g, w)
		}
	}
	// It takes the project's directory; the source host's /tmp/play isn't here.
	p, err := database.GetProject(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := database.GetConversationByID(ctx, parent.ConversationID)
	if err != nil || *conversation.Slug != "short-title" || *conversation.Cwd != p.Cwd || p.Cwd == "/tmp/play" || conversation.Archived {
		t.Fatalf("imported conversation: %+v %v", conversation, err)
	}
	metadata, err := database.GetWorkspaceConversation(ctx, parent.ConversationID)
	if err != nil || metadata.Project != project {
		t.Fatalf("membership: %+v %v", metadata, err)
	}
	subagents, err := database.GetSubagents(ctx, parent.ConversationID)
	if err != nil || len(subagents) != 1 || subagents[0].ConversationID != child.ConversationID {
		t.Fatalf("subagents: %+v %v", subagents, err)
	}
	if vm := conversationVMOf(t, database, child.ConversationID); vm.Name != "hub" || !vm.Shared || vm.Dir != "/home/exedev/hub" {
		t.Fatalf("subagent VM: %+v", vm)
	}
	if masters := ssh.calls(t, "master"); len(masters) != 1 {
		t.Fatalf("imported conversation's VM masters: %v", masters)
	}
	// Imported history is old: neither it nor its subagent is New, but replies
	// that arrive after the import are.
	wantAttention(t, database, nil, parent.ConversationID, child.ConversationID)
	addAgentReply(t, database, parent.ConversationID, db.MessageTypeAgent, "a new answer")
	addMessageUserDelivery(t, database, child.ConversationID, "call-after-import")
	wantAttention(t, database, map[string]bool{parent.ConversationID: true, child.ConversationID: true}, parent.ConversationID, child.ConversationID)
	// Importing again conflicts and changes nothing.
	if response := workspaceAPI(s, "POST", "/api/conversations/import", body); response.Code != 409 {
		t.Fatalf("re-import: %d %s", response.Code, response.Body.String())
	}
	// A VM project still setting up its base refuses imports, as it refuses
	// new conversations.
	p.VM = &db.ProjectVM{ManagedBaseVM: true, Integration: p.VM.Integration}
	if err := database.UpdateProject(ctx, project, *p); err != nil {
		t.Fatal(err)
	}
	if response := workspaceAPI(s, "POST", "/api/conversations/import", body); response.Code != 409 ||
		!strings.Contains(response.Body.String(), "no base VM yet") {
		t.Fatalf("import into a project without a base: %d %s", response.Code, response.Body.String())
	}
}

// Into a project with a directory: no VM, the project's directory, and
// neither the source host's channel ids nor its end-of-turn hooks. The
// source may be a live database, its latest writes still in its WAL.
func TestImportConversationsIntoDirectoryProject(t *testing.T) {
	t.Parallel()
	s, database, _, _ := newActionFixture(t, "true", false)
	project := "Commands"
	path := filepath.Join(t.TempDir(), "source.db")
	source, parent, child := newImportSource(t, path)
	if _, err := source.RegisterConversationHook(t.Context(), parent.ConversationID, db.ConversationHook{URL: "http://notify.int.exe.xyz/"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + "-wal"); err != nil {
		t.Fatalf("source has no WAL: %v", err)
	}
	workspaceResponse[map[string]any](t, workspaceAPI(s, "POST", "/api/conversations/import", importBody(path, project, parent.ConversationID)), http.StatusCreated)
	p, err := database.GetProject(t.Context(), project)
	if err != nil {
		t.Fatal(err)
	}
	wantAttention(t, database, nil, parent.ConversationID, child.ConversationID)
	for _, id := range []string{parent.ConversationID, child.ConversationID} {
		conversation, err := database.GetConversationByID(t.Context(), id)
		if err != nil || *conversation.Cwd != p.Cwd || len(db.ParseConversationOptions(conversation.ConversationOptions).EndOfTurnHooks) != 0 {
			t.Fatalf("imported %s: %+v %v", id, conversation, err)
		}
		if _, err := database.GetConversationVM(t.Context(), id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%s bound to a VM: %v", id, err)
		}
		messages, err := database.ListMessages(t.Context(), id)
		if err != nil || len(messages) != importedMessages {
			t.Fatalf("messages of %s: %d %v", id, len(messages), err)
		}
		for _, m := range messages {
			if m.ExternalMessageID != nil {
				t.Fatalf("message %s kept channel id %q", m.MessageID, *m.ExternalMessageID)
			}
		}
	}
}

// Refused imports change nothing.
func TestImportConversationsRefused(t *testing.T) {
	t.Parallel()
	s, database, _, _ := newActionFixture(t, "true", false)
	project := "Commands"
	dir := t.TempDir()
	path := filepath.Join(dir, "source.db")
	source, parent, child := newImportSource(t, path)
	source.Close()
	refuse := func(name, body, reason string) {
		t.Helper()
		response := workspaceAPI(s, "POST", "/api/conversations/import", body)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), reason) {
			t.Fatalf("%s: %d %s", name, response.Code, response.Body.String())
		}
		if _, err := database.GetConversationByID(context.Background(), parent.ConversationID); err == nil {
			t.Fatalf("%s: imported anyway", name)
		}
	}
	refuse("unknown project", importBody(path, "no-such-project", parent.ConversationID), "no project no-such-project")
	refuse("subagent", importBody(path, project, child.ConversationID), "not a top-level user conversation")

	// A copy of a database in WAL mode, without its -shm, in a directory
	// a read-only connection can't create one in.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	refuse("read-only WAL copy", importBody(path, project, parent.ConversationID), "needs its -wal and -shm files or a writable directory")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	workspaceResponse[map[string]any](t, workspaceAPI(s, "POST", "/api/conversations/import", importBody(path, project, parent.ConversationID)), http.StatusCreated)
	wantAttention(t, database, nil, parent.ConversationID, child.ConversationID)
}

// Conversation ids this Shelley wouldn't make import (the ones it can't
// use are refused by db.ImportConversations). An own VM's name comes from
// its conversation's id, so a VM project refuses ids that don't make an
// exe.dev VM name.
func TestImportConversationsRenamed(t *testing.T) {
	t.Parallel()
	s, database, _, _ := newActionFixture(t, "true", false)
	s.conversationVMs.exe = (&fakeExeDev{vms: map[string]string{}}).exec
	vmProject := workspaceResponse[db.Project](t, workspaceAPI(s, "POST", "/api/projects",
		`{"name":"Remote","cwd":"/home/exedev/repo","vm":{"base":"repo-base","integration":"me-exe"}}`), 201).Name
	refuse := func(name, path, project, id, reason string) {
		t.Helper()
		response := workspaceAPI(s, "POST", "/api/conversations/import", importBody(path, project, id))
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), reason) {
			t.Fatalf("%s: %d %s", name, response.Code, response.Body.String())
		}
		if _, err := database.GetConversationByID(t.Context(), id); err == nil {
			t.Fatalf("%s: imported anyway", name)
		}
	}

	path := renamedImportSource(t, "My Task 1", "My Task 1 helper")
	refuse("VM project", path, vmProject, "My Task 1", `"repo-base-my task 1" is not an exe.dev VM name`)
	workspaceResponse[map[string]any](t, workspaceAPI(s, "POST", "/api/conversations/import", importBody(path, "Commands", "My Task 1")), http.StatusCreated)
	for _, id := range []string{"My Task 1", "My Task 1 helper"} {
		if _, err := database.GetConversationByID(t.Context(), id); err != nil {
			t.Fatalf("imported %q: %v", id, err)
		}
	}
	// Nor can it move to a VM project later.
	if err := database.ChangeConversationVM(t.Context(), "My Task 1", &db.ProjectVM{Integration: "me-exe"}, "/home/exedev"); !errors.Is(err, db.ErrInvalid) ||
		!strings.Contains(err.Error(), `"shelley-my task 1" is not an exe.dev VM name`) {
		t.Fatalf("moving to an empty VM: %v", err)
	}
}
