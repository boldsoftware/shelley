package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/llm/predictable"
	"shelley.exe.dev/models"
)

// In workspace mode Shelley rediscovers its models every
// workspaceModelRefreshInterval, so an Assistant that follows its profile
// takes up a new default model, such as a new preferred model of the
// integration, at its next turn.
func TestWorkspaceAssistantFollowsPeriodicModelRefresh(t *testing.T) {
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	t.Setenv("HOME", t.TempDir())
	oldSvc, newSvc := predictable.NewService(), predictable.NewService()
	built := func(withNew bool) []models.Built {
		b := []models.Built{{ID: "model-a", Provider: models.ProviderBuiltIn, Service: oldSvc}}
		if withNew {
			b = append([]models.Built{{ID: "model-b", Provider: models.ProviderBuiltIn, Service: newSvc}}, b...)
		}
		return b
	}
	mgr, err := models.NewManager(&models.Config{Models: built(false)})
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(database, mgr, claudetool.ToolSetConfig{},
		slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelWarn})), false, "", "")
	srv.hooksDir = t.TempDir()
	refreshes := 0
	srv.SetModelCatalogRefresher(func(context.Context) ([]models.Built, bool, error) {
		refreshes++
		return built(true), false, nil
	}, false)
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	ts := httptest.NewServer(srv.tcpHandler(mux))
	t.Cleanup(ts.Close)
	e := &profileEnv{t: t, database: database, ps: newSvc, ts: ts, srv: srv}

	tick := func() {
		t.Helper()
		synctest.Test(t, func(t *testing.T) {
			done := make(chan struct{})
			go srv.workspaceModelRefreshRoutine(done)
			time.Sleep(workspaceModelRefreshInterval + time.Second)
			synctest.Wait()
			close(done)
		})
	}
	// Outside workspace mode nothing is rediscovered unasked.
	tick()
	if refreshes != 0 {
		t.Fatalf("refreshed %d times outside workspace mode", refreshes)
	}

	db.EnableWorkspaceMode(t, database)
	if err := srv.loadWorkspace(t.Context()); err != nil {
		t.Fatal(err)
	}
	id, err := srv.assistantID(t.Context())
	if err != nil || id == "" {
		t.Fatalf("assistant = %q, %v", id, err)
	}
	if conv, err := database.GetConversationByID(t.Context(), id); err != nil || *conv.Model != "model-a" {
		t.Fatalf("assistant before refresh: %+v, %v", conv, err)
	}

	tick()
	if refreshes != 1 {
		t.Fatalf("refreshed %d times in an interval, want 1", refreshes)
	}
	if got := srv.effectiveDefaultModel(srv.getModelList()); got != "model-b" {
		t.Fatalf("default after refresh = %q, want model-b", got)
	}
	n := len(listMessages(t, database, id))
	e.want(http.StatusAccepted, "POST", "/api/conversation/"+id+"/chat", `{"message":"echo: hi"}`)
	e.waitTurn(id, n)
	if conv, err := database.GetConversationByID(t.Context(), id); err != nil || *conv.Model != "model-b" {
		t.Fatalf("assistant after refresh: model %v, %v; want model-b", *conv.Model, err)
	}
	if len(newSvc.GetRecentRequests()) == 0 {
		t.Fatal("the turn did not go to model-b")
	}
}
