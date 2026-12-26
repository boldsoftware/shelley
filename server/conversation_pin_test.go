package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
)

func TestPinAndUnpinConversation(t *testing.T) {
	srv, database, _ := newTestServer(t)
	ctx := t.Context()

	conv, err := database.CreateConversation(ctx, nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}

	post := func(action, id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/conversation/"+id+"/"+action, nil)
		rec := httptest.NewRecorder()
		switch action {
		case "pin":
			srv.handlePinConversation(rec, req, id)
		case "unpin":
			srv.handleUnpinConversation(rec, req, id)
		case "archive":
			srv.handleArchiveConversation(rec, req, id)
		default:
			t.Fatalf("unknown action %q", action)
		}
		return rec
	}

	decode := func(t *testing.T, rec *httptest.ResponseRecorder) generated.Conversation {
		t.Helper()
		var got generated.Conversation
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v (body=%s)", err, rec.Body.String())
		}
		return got
	}

	// Pin an active conversation.
	rec := post("pin", conv.ConversationID)
	if rec.Code != http.StatusOK {
		t.Fatalf("pin status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	pinned := decode(t, rec)
	if pinned.PinnedAt == nil {
		t.Fatal("expected pinned_at to be set")
	}
	firstPinnedAt := *pinned.PinnedAt

	// Pinning an already-pinned conversation is idempotent.
	rec = post("pin", conv.ConversationID)
	if rec.Code != http.StatusOK {
		t.Fatalf("re-pin status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	repinned := decode(t, rec)
	if repinned.PinnedAt == nil || !repinned.PinnedAt.Equal(firstPinnedAt) {
		t.Fatalf("re-pin pinned_at = %v, want %v", repinned.PinnedAt, firstPinnedAt)
	}

	// Unpin a pinned conversation.
	rec = post("unpin", conv.ConversationID)
	if rec.Code != http.StatusOK {
		t.Fatalf("unpin status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	unpinned := decode(t, rec)
	if unpinned.PinnedAt != nil {
		t.Fatalf("expected pinned_at to be nil after unpin, got %v", *unpinned.PinnedAt)
	}

	// Archiving a pinned conversation clears its pin.
	if rec := post("pin", conv.ConversationID); rec.Code != http.StatusOK {
		t.Fatalf("pin before archive status = %d, want 200", rec.Code)
	}
	rec = post("archive", conv.ConversationID)
	if rec.Code != http.StatusOK {
		t.Fatalf("archive status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	archived := decode(t, rec)
	if archived.PinnedAt != nil {
		t.Fatalf("expected pinned_at to be nil after archive, got %v", *archived.PinnedAt)
	}

	// Invalid pin/unpin requests fail explicitly.
	cases := []struct {
		name   string
		action string
		id     string
		status int
	}{
		{name: "missing pin", action: "pin", id: "does-not-exist", status: http.StatusNotFound},
		{name: "archived pin", action: "pin", id: conv.ConversationID, status: http.StatusConflict},
		{name: "missing unpin", action: "unpin", id: "does-not-exist", status: http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := post(tc.action, tc.id)
			if rec.Code != tc.status {
				t.Fatalf("%s status = %d, want %d (body=%s)", tc.name, rec.Code, tc.status, rec.Body.String())
			}
		})
	}
}
