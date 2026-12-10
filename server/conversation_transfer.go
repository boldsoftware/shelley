package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"

	"shelley.exe.dev/db"
)

// A conversation moves to another Shelley in three steps: GET
// /api/conversation/<id>/export here, POST /api/conversations/import-bundle
// there, then POST /api/conversation/<id>/moved here. See API.md.

func (s *Server) handleExportConversation(w http.ResponseWriter, r *http.Request) {
	bundle, err := s.db.ExportConversation(r.Context(), r.PathValue("id"))
	if err != nil {
		s.workspaceHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, bundle)
}

func (s *Server) handleImportConversationBundle(w http.ResponseWriter, r *http.Request) {
	// Not strict: a newer Shelley's bundle may have fields this one lacks.
	var bundle db.ImportedConversation
	if err := json.NewDecoder(r.Body).Decode(&bundle); err != nil {
		http.Error(w, "Invalid bundle: "+err.Error(), http.StatusBadRequest)
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		s.internalError(w, "No home directory", err)
		return
	}
	// The source's directories, where they exist here.
	from := derefString(bundle.Conversation.Cwd)
	bundle.SetCwds(func(cwd *string) *string {
		if cwd == nil {
			return &home
		}
		if info, err := os.Stat(*cwd); err != nil || !info.IsDir() {
			return &home
		}
		return cwd
	})
	if err := s.db.ImportConversationBundle(r.Context(), bundle); err != nil {
		s.workspaceHTTPError(w, err)
		return
	}
	id := bundle.Conversation.ConversationID
	conversation, err := s.db.GetConversationByID(r.Context(), id)
	if err != nil {
		s.internalError(w, "Failed to load imported conversation", err)
		return
	}
	// Its profile label may name a project here.
	if member, err := s.inProject(r.Context(), id); err != nil {
		s.internalError(w, "Failed to load conversation's project", err)
		return
	} else if member {
		s.notifyWorkspaceChanged()
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"conversation_id": id, "slug": conversation.Slug,
		"cwd": *conversation.Cwd, "cwd_kept": *conversation.Cwd == from,
	})
}

func (s *Server) handleConversationMoved(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		To string `json:"to"`
	}
	if !decodeStrict(w, r, &req) {
		return
	}
	if u, err := url.Parse(req.To); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		http.Error(w, "to must be an http(s) URL", http.StatusBadRequest)
		return
	}
	done, ok := s.beginConversationMutation(w, r, id, "move")
	if !ok {
		return
	}
	defer done()
	ctx := r.Context()
	member, err := s.inProject(ctx, id)
	if err != nil {
		s.internalError(w, "Failed to load conversation's project", err, "conversationID", id)
		return
	}
	conversation, err := s.db.MarkConversationMoved(ctx, id, req.To)
	if err != nil {
		s.workspaceHTTPError(w, err)
		return
	}
	s.mu.Lock()
	manager := s.activeConversations[id]
	s.mu.Unlock()
	if manager != nil {
		manager.cancelIdleCompaction()
	}
	if member {
		s.notifyWorkspaceChanged()
	}
	// Clients showing it follow moved_to.
	s.notifySubscribers(ctx, id)
	writeJSON(w, http.StatusOK, conversation)
}
