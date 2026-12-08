package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"text/template"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/exeenv"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/skills"
)

func skillsRequest(t *testing.T, handler http.Handler, cwd, id string) (*httptest.ResponseRecorder, SkillsResponse) {
	t.Helper()
	query := url.Values{"cwd": {cwd}}
	if id != "" {
		query.Set("conversation_id", id)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/skills?"+query.Encode(), nil))
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("catalog responses must not be cached across contexts")
	}
	var response SkillsResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Skills == nil {
			t.Fatal("skills must be an array, not null")
		}
	}
	return w, response
}

func writeCatalogSkill(t *testing.T, root, name, description, when string) string {
	t.Helper()
	path := filepath.Join(root, name, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: "+name+"\ndescription: "+description+"\nwhen: "+when+"\n---\nPRIVATE INSTRUCTION BODY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSkillsDraftDiscovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	server, database, _ := newTestServer(t)
	cwd := t.TempDir()
	if out, err := exec.Command("git", "init", cwd).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s: %v", out, err)
	}
	selected := filepath.Join(cwd, "nested")
	if err := os.Mkdir(selected, 0o755); err != nil {
		t.Fatal(err)
	}
	file := writeCatalogSkill(t, filepath.Join(cwd, ".skills"), "catalog-file", "Project skill.", "")
	writeCatalogSkill(t, filepath.Join(cwd, ".skills"), "catalog-hidden", "Filtered skill.", "unknown-environment")
	writeCatalogSkill(t, filepath.Join(cwd, ".skills"), "catalog-exe", "VM skill.", "exe.dev")
	user := writeCatalogSkill(t, filepath.Join(os.Getenv("HOME"), ".config", "agents", "skills"), "catalog-user", "User skill.", "")
	integration := skills.Skill{Name: "catalog-remote", Description: "Remote skill.", Activate: "curl -s https://remote.example/", Source: "https://remote.example/", Origin: "Integration", Body: "PRIVATE REMOTE BODY"}
	integrations := []skills.Skill{integration, {Name: "catalog-file", Description: "Shadowed remote skill.", Source: "https://remote.example/shadowed", Origin: "Integration"}}
	server.integrationSkills = newIntegrationSkillCache(server.logger, func(context.Context, []skills.Skill) ([]skills.Skill, error) {
		return integrations, nil
	})
	draft, err := database.CreateDraftConversation(t.Context(), &cwd, nil, db.ConversationOptions{}, "unsent")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", draft.ConversationID} {
		t.Run("conversation="+id, func(t *testing.T) {
			w, response := skillsRequest(t, http.HandlerFunc(server.handleSkills), selected, id)
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			want := make([]SkillCatalogEntry, 0)
			for _, skill := range collectSkills(selected, "", integrations, skills.Env{ExeDev: isExeDev()}) {
				want = append(want, skillCatalogEntry(skill))
			}
			if !reflect.DeepEqual(response.Skills, want) {
				t.Fatalf("catalog differs from prompt discovery:\ngot %+v\nwant %+v", response.Skills, want)
			}
			byName := make(map[string]SkillCatalogEntry)
			for _, skill := range response.Skills {
				byName[skill.Name] = skill
			}
			for _, tc := range []struct{ name, path, origin string }{
				{"catalog-file", file, "File"},
				{"catalog-user", user, "File"},
				{"catalog-remote", integration.Source, "Integration"},
				{"schedule", "skills/builtin/schedule/SKILL.md", "Built into Shelley"},
			} {
				got, ok := byName[tc.name]
				if !ok || got.SourcePath != tc.path || got.Origin != tc.origin {
					t.Errorf("%s source = %+v", tc.name, got)
				}
			}
			if !slices.Equal(byName["catalog-file"].ShadowedSources, []string{"https://remote.example/shadowed"}) {
				t.Errorf("shadowed sources: %+v", byName["catalog-file"])
			}
			if _, ok := byName["catalog-hidden"]; ok {
				t.Error("unknown environment skill was not filtered")
			}
			if _, ok := byName["catalog-exe"]; ok != isExeDev() {
				t.Error("exe.dev filtering differs from current environment")
			}
			if strings.Contains(w.Body.String(), "PRIVATE") || strings.Contains(w.Body.String(), `"body"`) {
				t.Fatal("instruction bodies leaked")
			}
		})
	}
	messages, err := database.ListMessages(t.Context(), draft.ConversationID)
	if err != nil || len(messages) != 0 || len(server.activeConversations) != 0 {
		t.Fatalf("read created conversation state: messages=%d managers=%d err=%v", len(messages), len(server.activeConversations), err)
	}
}

func TestSkillsConversationSnapshot(t *testing.T) {
	t.Parallel()
	server, database, _ := newTestServer(t)
	cwd := t.TempDir()
	parent, err := database.CreateConversation(t.Context(), nil, true, &cwd, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	child, err := database.CreateSubagentConversation(t.Context(), "child", parent.ConversationID, &cwd)
	if err != nil {
		t.Fatal(err)
	}
	// Snapshot reads must never consult current integrations or filesystem.
	server.integrationSkills = &integrationSkillCache{discover: func(context.Context, []skills.Skill) ([]skills.Skill, error) {
		t.Fatal("conversation snapshot rediscovered integrations")
		return nil, nil
	}}
	for _, conversation := range []*generated.Conversation{parent, child} {
		t.Run(conversation.ConversationID, func(t *testing.T) {
			id := conversation.ConversationID
			add := func(prompt string, metadata any, excluded bool) {
				t.Helper()
				_, err := database.CreateMessage(t.Context(), db.CreateMessageParams{
					ConversationID: id, Type: db.MessageTypeSystem, LLMData: llm.UserStringMessage(prompt), DisplayData: metadata, ExcludedFromContext: excluded,
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			add(wrapSkillCatalog(skills.ToPromptXML([]skills.Skill{{Name: "old-generation"}})), nil, false)
			if err := database.QueriesTx(t.Context(), func(q *generated.Queries) error {
				_, err := q.IncrementConversationGeneration(t.Context(), id)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			add(wrapSkillCatalog(skills.ToPromptXML([]skills.Skill{{Name: "older-current-prompt"}})), nil, false)
			original := []skills.Skill{
				{Name: "retained", Description: "Original.", Path: "/gone/SKILL.md", ShadowedSources: []string{"/other/SKILL.md"}},
				{Name: "removed-by-hook", Description: "Removed."},
				{Name: "changed-by-hook", Activate: "old command", Source: "old source", Origin: "Integration"},
			}
			postHook := []skills.Skill{
				{Name: "retained", Description: "Post-hook description."},
				{Name: "changed-by-hook", Description: "Changed.", Activate: "new command"},
				{Name: "added-by-hook", Description: "Added < & >.", Activate: "curl -s https://new.example/?x=1&y=2"},
			}
			add("PRIVATE SYSTEM TEXT\n"+wrapSkillCatalog(skills.ToPromptXML(postHook)), systemPromptDisplayData(claudetool.ToolSetConfig{DisableAllTools: true}, original), false)
			add(wrapSkillCatalog(skills.ToPromptXML([]skills.Skill{{Name: "excluded"}})), nil, true)
			before, err := database.ListMessages(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			w, response := skillsRequest(t, http.HandlerFunc(server.handleSkills), cwd, id)
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			want := []SkillCatalogEntry{
				{Name: "retained", Description: "Post-hook description.", Activate: "shelley skill cat retained", SourcePath: "/gone/SKILL.md", Origin: "File", ShadowedSources: []string{"/other/SKILL.md"}},
				{Name: "changed-by-hook", Description: "Changed.", Activate: "new command"},
				{Name: "added-by-hook", Description: "Added < & >.", Activate: "curl -s https://new.example/?x=1&y=2"},
			}
			if !reflect.DeepEqual(response.Skills, want) {
				t.Fatalf("got %+v, want %+v", response.Skills, want)
			}
			if strings.Contains(w.Body.String(), "PRIVATE") {
				t.Fatal("full prompt leaked")
			}
			after, err := database.ListMessages(t.Context(), id)
			if err != nil || !reflect.DeepEqual(before, after) || len(server.activeConversations) != 0 {
				t.Fatalf("catalog read changed conversation state: %v", err)
			}
		})
	}
}

func TestSkillsErrors(t *testing.T) {
	t.Parallel()
	server, database, _ := newTestServer(t)
	cwd := t.TempDir()
	file := filepath.Join(cwd, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	create := func(prompt any) string {
		t.Helper()
		conversation, err := database.CreateConversation(t.Context(), nil, true, &cwd, nil, db.ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if prompt != nil {
			if _, err := database.CreateMessage(t.Context(), db.CreateMessageParams{ConversationID: conversation.ConversationID, Type: db.MessageTypeSystem, LLMData: prompt}); err != nil {
				t.Fatal(err)
			}
		}
		return conversation.ConversationID
	}
	emptyConversation := create(nil)
	oldPrompt := create(llm.UserStringMessage(wrapSkillCatalog(skills.ToPromptXML([]skills.Skill{{Name: "old"}}))))
	if err := database.QueriesTx(t.Context(), func(q *generated.Queries) error {
		_, err := q.IncrementConversationGeneration(t.Context(), oldPrompt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	malformedPrompt := create(llm.UserStringMessage(wrapSkillCatalog("<available_skills><skill>")))
	malformedMessage := create("not an LLM message")
	noSkills := create(llm.UserStringMessage("A hook replaced the entire catalog."))
	for _, tc := range []struct {
		name, cwd, id string
		status        int
	}{
		{"missing cwd", "", "", 400},
		{"relative cwd", ".", "", 400},
		{"missing directory", filepath.Join(cwd, "missing"), "", 400},
		{"file cwd", file, "", 400},
		{"unknown conversation", cwd, "nonexistent", 404},
		{"conversation without messages discovers", cwd, emptyConversation, 200},
		{"only old generation prompt", cwd, oldPrompt, 409},
		{"malformed prompt", cwd, malformedPrompt, 500},
		{"malformed message", cwd, malformedMessage, 500},
		{"hook removed skills", cwd, noSkills, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, response := skillsRequest(t, http.HandlerFunc(server.handleSkills), tc.cwd, tc.id)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s; want %d", w.Code, w.Body.String(), tc.status)
			}
			if tc.status == 200 && tc.id != emptyConversation && len(response.Skills) != 0 {
				t.Fatalf("absent catalog must not rediscover: %+v", response.Skills)
			}
		})
	}
}

func TestSkillsStartedConversationIgnoresCwd(t *testing.T) {
	t.Parallel()
	server, database, _ := newTestServer(t)
	gone := filepath.Join(t.TempDir(), "gone")
	conversation, err := database.CreateConversation(t.Context(), nil, true, &gone, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	prompt := wrapSkillCatalog(skills.ToPromptXML([]skills.Skill{{Name: "foo", Description: "Foo.", Activate: "load foo"}}))
	if _, err := database.CreateMessage(t.Context(), db.CreateMessageParams{ConversationID: conversation.ConversationID, Type: db.MessageTypeSystem, LLMData: llm.UserStringMessage(prompt)}); err != nil {
		t.Fatal(err)
	}
	w, response := skillsRequest(t, http.HandlerFunc(server.handleSkills), gone, conversation.ConversationID)
	if w.Code != http.StatusOK || len(response.Skills) != 1 || response.Skills[0].Name != "foo" {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

func TestSelectedSkills(t *testing.T) {
	t.Parallel()
	server, database, _ := newTestServer(t)
	cwd := t.TempDir()
	conversation, err := database.CreateConversation(t.Context(), nil, true, &cwd, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	prompt := wrapSkillCatalog(skills.ToPromptXML([]skills.Skill{
		{Name: "a", Description: "A.", Activate: "load a"},
		{Name: "b", Description: "B.", Activate: "load b"},
		{Name: "ambiguous", Activate: "one"},
		{Name: "ambiguous", Activate: "two"},
	}))
	if _, err := database.CreateMessage(t.Context(), db.CreateMessageParams{ConversationID: conversation.ConversationID, Type: db.MessageTypeSystem, LLMData: llm.UserStringMessage(prompt)}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, message string
		names, want   []string
		status        int
	}{
		{"no skills", "/anything", nil, nil, 200},
		{"valid", "hi", []string{"a", "b"}, []string{"a", "b"}, 200},
		{"deduped", "hi", []string{"b", "a", "b"}, []string{"b", "a"}, 200},
		{"unknown", "hi", []string{"a", "nope"}, nil, 400},
		{"ambiguous", "hi", []string{"ambiguous"}, nil, 400},
		{"empty message", "  ", []string{"a"}, nil, 400},
		{"slash command", "/help", []string{"a"}, nil, 400},
		{"btw", "/btw hi", []string{"a"}, nil, 400},
		{"shell", "!ls", []string{"a"}, nil, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, status, err := server.validateSelectedSkills(t.Context(), tc.message, cwd, conversation.ConversationID, "", tc.names)
			if status != tc.status || (err != nil) != (tc.status != 200) || !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, %d, %v; want %v, %d", got, status, err, tc.want, tc.status)
			}
		})
	}
	content := []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}
	got := withSkillMentions(content, []string{"a", "b"})
	if got[0].Text != "Use the following skills: `a`, `b`.\n\nhi" || content[0].Text != "hi" {
		t.Fatalf("got %q (input %q)", got[0].Text, content[0].Text)
	}
}

func TestSkillsRoute(t *testing.T) {
	t.Parallel()
	server, _, _ := newTestServer(t)
	mux := http.NewServeMux()
	server.RegisterRoutes(mux)
	w, _ := skillsRequest(t, mux, "", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("GET route status = %d", w.Code)
	}
}

func wrapSkillCatalog(catalog string) string {
	return "<skills>\nWhen a task matches a skill's description, run its activation command to read the instructions.\n" + catalog + "\n</skills>"
}

func TestParsePromptSkills(t *testing.T) {
	t.Parallel()
	valid := skills.ToPromptXML([]skills.Skill{{Name: "test", Description: "Use <this> & 'that'.", Activate: "printf 'a&b'"}})
	wrapped := wrapSkillCatalog(valid)
	example := wrapSkillCatalog(skills.ToPromptXML([]skills.Skill{{Name: "example", Description: "Not a real skill."}}))
	guidance := func(text string) string {
		return "<guidance>\n<root_guidance file=\"/project/AGENTS.md\">\n" + text + "\n</root_guidance>\n</guidance>\n"
	}
	for _, tc := range []struct {
		name, prompt string
		count        int
		wantError    bool
	}{
		{"empty", "", 0, false},
		{"arbitrary prompt markup", "<bad tag>\n" + wrapped + "\n<not XML", 1, false},
		{"literal opening in guidance", guidance("The catalog uses <available_skills>.") + wrapped, 1, false},
		{"complete example in guidance", guidance(example) + wrapped, 1, false},
		{"quoted guidance closing tag", guidance("The closing tag is:\n</guidance>\n"+example) + wrapped, 1, false},
		{"unclosed fence in guidance", guidance("```xml\n"+example) + wrapped, 1, false},
		{"hook removed actual catalog", guidance(example), 0, false},
		{"hook removed catalog contents", guidance(example) + wrapSkillCatalog(""), 0, true},
		{"hook replaced actual catalog", example + "\n" + wrapped, 1, false},
		{"fenced example before actual", "```xml\n" + example + "\n```\n" + wrapped, 1, false},
		{"fenced example after actual", wrapped + "\n~~~~xml\n" + example + "\n~~~~~", 1, false},
		{"unwrapped example", valid, 0, false},
		{"inline opening", "The <skills> and <available_skills> tags delimit skills.", 0, false},
		{"empty block", wrapSkillCatalog("<available_skills>\n</available_skills>"), 0, false},
		{"unterminated wrapper", "<skills>\n" + valid, 0, true},
		{"unterminated catalog", wrapSkillCatalog("<available_skills>"), 0, true},
		{"malformed xml", wrapSkillCatalog("<available_skills><skill></available_skills>"), 0, true},
		{"malformed actual after valid guidance", guidance(example) + wrapSkillCatalog("<available_skills><skill>"), 0, true},
		{"malformed final section", wrapped + "\n<skills>\n<available_skills>", 0, true},
		{"missing activation", wrapSkillCatalog("<available_skills><skill><name>x</name></skill></available_skills>"), 0, true},
		{"missing name", wrapSkillCatalog("<available_skills><skill><activate>x</activate></skill></available_skills>"), 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parsePromptSkills(tc.prompt)
			if (err != nil) != tc.wantError || len(got) != tc.count {
				t.Fatalf("got %+v, %v", got, err)
			}
			if !tc.wantError && got == nil {
				t.Fatal("empty catalog must not be nil")
			}
			if len(got) == 1 && (got[0].Name != "test" || got[0].Description != "Use <this> & 'that'." || got[0].Activate != "printf 'a&b'") {
				t.Fatalf("wrong catalog or XML entities not decoded: %+v", got)
			}
		})
	}
}

func TestParsePromptSkillsDuplicates(t *testing.T) {
	prompt := wrapSkillCatalog(skills.ToPromptXML([]skills.Skill{
		{Name: "ambiguous", Activate: "one"},
		{Name: "ambiguous", Activate: "two"},
		{Name: "same", Activate: "same"},
		{Name: "same", Activate: "same"},
		{Name: "other", Activate: "other"},
	}))
	got, err := parsePromptSkills(prompt)
	if err != nil || len(got) != 3 || !got[0].Unavailable || !got[1].Unavailable || got[2].Unavailable {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestLegacyDuplicateSkillMetadata(t *testing.T) {
	for _, tc := range []struct {
		name         string
		descriptions []string
		metadata     bool
		resolved     bool
	}{
		{"distinct with metadata", []string{"first", "second"}, true, true},
		{"same with metadata", []string{"same", "same"}, true, false},
		{"distinct without metadata", []string{"first", "second"}, false, false},
		{"same without metadata", []string{"same", "same"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, database, _ := newTestServer(t)
			cwd := t.TempDir()
			conversation, err := database.CreateConversation(t.Context(), nil, true, &cwd, nil, db.ConversationOptions{})
			if err != nil {
				t.Fatal(err)
			}
			old := []skills.Skill{
				{Name: "duplicate", Description: tc.descriptions[0], Path: "/first/SKILL.md"},
				{Name: "duplicate", Description: tc.descriptions[1], Path: "/second/SKILL.md"},
				{Name: "other"},
			}
			var metadata any
			if tc.metadata {
				metadata = systemPromptDisplayData(claudetool.ToolSetConfig{DisableAllTools: true}, old)
			}
			_, err = database.CreateMessage(t.Context(), db.CreateMessageParams{ConversationID: conversation.ConversationID, Type: db.MessageTypeSystem, LLMData: llm.UserStringMessage(wrapSkillCatalog(skills.ToPromptXML(old))), DisplayData: metadata})
			if err != nil {
				t.Fatal(err)
			}
			w, response := skillsRequest(t, http.HandlerFunc(server.handleSkills), cwd, conversation.ConversationID)
			if w.Code != 200 || len(response.Skills) != 2 || response.Skills[0].Unavailable == tc.resolved || response.Skills[1].Unavailable {
				t.Fatalf("status %d, catalog %+v", w.Code, response.Skills)
			}
			if tc.resolved && (response.Skills[0].SourcePath != "/first/SKILL.md" || !slices.Equal(response.Skills[0].ShadowedSources, []string{"/second/SKILL.md"})) {
				t.Fatalf("sources %+v", response.Skills[0])
			}
		})
	}
}

func TestParsePromptSkillsTemplates(t *testing.T) {
	t.Parallel()
	catalog := skills.ToPromptXML([]skills.Skill{{Name: "actual", Description: "Actual skill."}})
	example := wrapSkillCatalog(skills.ToPromptXML([]skills.Skill{{Name: "example"}}))
	for _, tc := range []struct {
		name, source string
		data         any
	}{
		{"top-level", systemPromptTemplate, SystemPromptData{
			SkillsXML: catalog,
			Codebase: &CodebaseInfo{
				InjectFiles: []string{"AGENTS.md", "CLAUDE.md"},
				InjectFileContents: map[string]string{
					"AGENTS.md": "The catalog uses <available_skills>.\n</guidance>\n" + example,
					"CLAUDE.md": "Here is another example:\n" + example,
				},
			},
		}},
		{"child", subagentSystemPromptTemplate, SubagentSystemPromptData{SkillsXML: catalog, InitialWorkingDirectory: "/project", ShelleyDBPath: "/tmp/shelley.db"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := template.New(tc.name).Parse(tc.source)
			if err != nil {
				t.Fatal(err)
			}
			var prompt strings.Builder
			if err := tmpl.Execute(&prompt, tc.data); err != nil {
				t.Fatal(err)
			}
			got, err := parsePromptSkills(prompt.String())
			if err != nil || len(got) != 1 || got[0].Name != "actual" {
				t.Fatalf("template catalog = %+v, err=%v", got, err)
			}
		})
	}
}

// TestProfilePinnedSkill verifies that the built-in exe-vm-conversations skill
// is listed, in the prompt and the catalog, only for Assistant conversations
// with an exe-dev integration attached: not for other profiles, not for their
// subagents, and not without the integration.
func TestProfilePinnedSkill(t *testing.T) {
	t.Parallel()
	const name = "exe-vm-conversations"
	e := newProfileEnv(t)
	env, err := exeenv.New("https", "example.test")
	if err != nil {
		t.Fatal(err)
	}
	var attached []reflectionIntegration
	e.srv.listIntegrations = func(context.Context) (exeenv.Environment, []reflectionIntegration, error) {
		return env, attached, nil
	}
	cwd := t.TempDir()
	catalogLists := func(id string) bool {
		t.Helper()
		query := url.Values{"cwd": {cwd}}
		if id != "" {
			query.Set("conversation_id", id)
		}
		var response SkillsResponse
		if err := json.Unmarshal([]byte(e.want(200, "GET", "/api/skills?"+query.Encode(), "")), &response); err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(response.Skills, func(s SkillCatalogEntry) bool { return s.Name == name })
	}
	// listed starts a conversation with profile and reports whether its
	// prompt and catalog list the skill, before and after it starts.
	listed := func(profile string) bool {
		t.Helper()
		unstarted, err := e.database.CreateConversation(t.Context(), nil, true, &cwd, nil, db.ConversationOptions{Profile: profile})
		if err != nil {
			t.Fatal(err)
		}
		before := catalogLists(unstarted.ConversationID)
		var created struct {
			ConversationID string `json:"conversation_id"`
		}
		body, _ := json.Marshal(map[string]any{"message": "hello", "cwd": cwd, "conversation_options": map[string]string{"profile": profile}})
		if err := json.Unmarshal([]byte(e.want(201, "POST", "/api/conversations/new", string(body))), &created); err != nil {
			t.Fatal(err)
		}
		e.waitTurn(created.ConversationID, 0)
		prompt := strings.Contains(systemText(e.lastTurnRequest()), "<name>"+name+"</name>")
		if catalog := catalogLists(created.ConversationID); prompt != catalog || prompt != before {
			t.Fatalf("%s: prompt lists it %v, catalog %v, before the first message %v", profile, prompt, catalog, before)
		}
		return prompt
	}

	attached = []reflectionIntegration{{Name: "proxy", Type: "http-proxy"}}
	if listed("Assistant") {
		t.Fatal("listed without an exe-dev integration")
	}
	attached = append(attached, reflectionIntegration{Name: "exe-dev", Type: "exe-dev"})
	if !listed("Assistant") {
		t.Fatal("not listed for the Assistant with an exe-dev integration")
	}
	if listed("Default") {
		t.Fatal("listed for the Default profile")
	}
	if catalogLists("") {
		t.Fatal("listed for a conversation with no profile")
	}
	// The first message may select it in the profile that lists it.
	for profile, code := range map[string]int{"Assistant": 201, "Default": 400} {
		body, _ := json.Marshal(map[string]any{"message": "hello", "cwd": cwd, "conversation_options": map[string]string{"profile": profile}, "skills": []string{name}})
		var created struct {
			ConversationID string `json:"conversation_id"`
		}
		if got := e.want(code, "POST", "/api/conversations/new", string(body)); code == 201 {
			if err := json.Unmarshal([]byte(got), &created); err != nil {
				t.Fatal(err)
			}
			e.waitTurn(created.ConversationID, 0)
		}
	}

	// A one-turn +Assistant mention brings its skills; the next turn doesn't.
	var created struct {
		ConversationID string `json:"conversation_id"`
	}
	if err := json.Unmarshal([]byte(e.want(201, "POST", "/api/conversations/new", `{"message":"+Assistant hello","cwd":"`+cwd+`"}`)), &created); err != nil {
		t.Fatal(err)
	}
	e.waitTurn(created.ConversationID, 0)
	if !strings.Contains(systemText(e.lastTurnRequest()), "<name>"+name+"</name>") {
		t.Fatal("not listed for a +Assistant turn")
	}
	before := len(listMessages(t, e.database, created.ConversationID))
	e.want(202, "POST", "/api/conversation/"+created.ConversationID+"/chat", `{"message":"ordinary followup"}`)
	e.waitTurn(created.ConversationID, before)
	if strings.Contains(systemText(e.lastTurnRequest()), "<name>"+name+"</name>") {
		t.Fatal("listed after the +Assistant turn")
	}

	// Switching profiles brings and drops the skills pinned to them, even if
	// the settings are the same.
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, ".skills", "work-skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".skills", "work-skill", "SKILL.md"), []byte("---\nname: work-skill\ndescription: For work.\nprofiles: [Work]\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.want(201, "POST", "/api/profiles", `{"name":"Work"}`)
	e.want(201, "POST", "/api/profiles", `{"name":"Play"}`)
	if err := json.Unmarshal([]byte(e.want(201, "POST", "/api/conversations/new", `{"message":"hello","cwd":"`+work+`","conversation_options":{"profile":"Play"}}`)), &created); err != nil {
		t.Fatal(err)
	}
	e.waitTurn(created.ConversationID, 0)
	for _, profile := range []string{"Work", "Play"} {
		e.want(200, "POST", "/api/conversation/"+created.ConversationID+"/settings", `{"profile":"`+profile+`"}`)
		before := len(listMessages(t, e.database, created.ConversationID))
		e.want(202, "POST", "/api/conversation/"+created.ConversationID+"/chat", `{"message":"again"}`)
		e.waitTurn(created.ConversationID, before)
		var response SkillsResponse
		if err := json.Unmarshal([]byte(e.want(200, "GET", "/api/skills?"+url.Values{"cwd": {work}, "conversation_id": {created.ConversationID}}.Encode(), "")), &response); err != nil {
			t.Fatal(err)
		}
		catalog := slices.ContainsFunc(response.Skills, func(s SkillCatalogEntry) bool { return s.Name == "work-skill" })
		prompt := strings.Contains(systemText(e.lastTurnRequest()), "<name>work-skill</name>")
		if want := profile == "Work"; prompt != want || catalog != want {
			t.Fatalf("on %s: prompt lists work-skill %v, catalog %v", profile, prompt, catalog)
		}
	}

	// Subagents carry no profile, so an Assistant's subagent doesn't list it.
	parent, err := e.database.CreateConversation(t.Context(), nil, true, &cwd, nil, db.ConversationOptions{Profile: "Assistant"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.database.CreateSubagentConversation(t.Context(), "subagent", parent.ConversationID, &cwd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.getOrCreateConversationManager(t.Context(), child.ConversationID, ""); err != nil {
		t.Fatal(err)
	}
	msgs := listMessages(t, e.database, child.ConversationID)
	if len(msgs) == 0 || msgs[0].Type != string(db.MessageTypeSystem) || msgs[0].LlmData == nil {
		t.Fatalf("subagent has no system prompt: %+v", msgs)
	}
	if !strings.Contains(*msgs[0].LlmData, "exe_dev_integrations") || strings.Contains(*msgs[0].LlmData, name) {
		t.Fatalf("subagent prompt: %s", *msgs[0].LlmData)
	}
}

func TestSubagentProfilePinnedSkill(t *testing.T) {
	t.Parallel()
	e := newProfileEnv(t)
	ctx := t.Context()
	cwd := t.TempDir()
	path := filepath.Join(cwd, ".skills", "child-skill", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: child-skill\ndescription: Test skill.\nprofiles: [Child]\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.want(201, "POST", "/api/profiles", `{"name":"Child"}`)
	parent, err := e.database.CreateConversation(ctx, nil, true, &cwd, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id, _, _, _, _, err := NewSubagentRunner(e.srv).PrepareSubagent(ctx, "child", parent.ConversationID, cwd, "Child", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkCatalog := func(stage string) {
		t.Helper()
		catalog, _, err := e.srv.skillCatalog(ctx, cwd, id, "")
		if err != nil || !slices.ContainsFunc(catalog, func(s SkillCatalogEntry) bool { return s.Name == "child-skill" }) {
			t.Errorf("%s: child skill missing from catalog %+v (err: %v)", stage, catalog, err)
		}
	}
	checkCatalog("before prompt")
	if _, err := e.srv.getOrCreateConversationManager(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	msgs := listMessages(t, e.database, id)
	if len(msgs) == 0 || msgs[0].Type != string(db.MessageTypeSystem) {
		t.Fatal("child has no system prompt")
	}
	// Once the prompt exists, the catalog reads the skills from that snapshot.
	checkCatalog("after prompt")
}

// TestProfileSwitchWithoutIntegrationListing verifies that a label-only
// switch renders a new prompt, when it can't list the integrations, only if
// that might change the skills listed.
func TestProfileSwitchWithoutIntegrationListing(t *testing.T) {
	t.Parallel()
	e := newProfileEnv(t)
	env, err := exeenv.New("https", "example.test")
	if err != nil {
		t.Fatal(err)
	}
	var listErr error
	e.srv.listIntegrations = func(context.Context) (exeenv.Environment, []reflectionIntegration, error) {
		if listErr != nil {
			return env, nil, listErr
		}
		return env, []reflectionIntegration{{Name: "exe-dev", Type: "exe-dev"}}, nil
	}
	pinned := t.TempDir()
	if err := os.MkdirAll(filepath.Join(pinned, ".skills", "work-skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pinned, ".skills", "work-skill", "SKILL.md"), []byte("---\nname: work-skill\ndescription: For work.\nwhen: exe-dev-integration\nprofiles: Work\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.want(201, "POST", "/api/profiles", `{"name":"Work"}`)
	e.want(201, "POST", "/api/profiles", `{"name":"Play"}`)
	for _, tc := range []struct {
		cwd   string
		added int
	}{{t.TempDir(), 1}, {pinned, 2}} {
		listErr = nil
		var created struct {
			ConversationID string `json:"conversation_id"`
		}
		if err := json.Unmarshal([]byte(e.want(201, "POST", "/api/conversations/new", `{"message":"hello","cwd":"`+tc.cwd+`","conversation_options":{"profile":"Work"}}`)), &created); err != nil {
			t.Fatal(err)
		}
		id := created.ConversationID
		e.waitTurn(id, 0)
		if got := strings.Contains(systemText(e.lastTurnRequest()), "<name>work-skill</name>"); got != (tc.cwd == pinned) {
			t.Fatalf("%s: prompt lists work-skill: %v", tc.cwd, got)
		}
		listErr = errors.New("reflection timed out")
		n := len(listMessages(t, e.database, id))
		e.want(200, "POST", "/api/conversation/"+id+"/settings", `{"profile":"Play"}`)
		if got := len(listMessages(t, e.database, id)) - n; got != tc.added {
			t.Fatalf("%s: the switch added %d messages, want %d", tc.cwd, got, tc.added)
		}
		var response SkillsResponse
		if err := json.Unmarshal([]byte(e.want(200, "GET", "/api/skills?"+url.Values{"cwd": {tc.cwd}, "conversation_id": {id}}.Encode(), "")), &response); err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(response.Skills, func(s SkillCatalogEntry) bool { return s.Name == "work-skill" }) {
			t.Fatalf("%s: still listed after the switch", tc.cwd)
		}
	}
}
