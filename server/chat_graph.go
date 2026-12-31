package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"shelley.exe.dev/db/generated"
)

type chatGraph struct {
	LatestChecks   []graphCheck   `json:"latestChecks,omitempty"`
	Checks         []graphCheck   `json:"checks,omitempty"`
	Investigation  []graphExcerpt `json:"investigation,omitempty"`
	NarrativeState string         `json:"narrativeState,omitempty"`
	Working        []graphWorking `json:"working,omitempty"`
	Version        string         `json:"version"`
	Graphs         []graphDrawing `json:"graphs"`
	Unresolved     int            `json:"unresolved"`
	Notice         string         `json:"notice,omitempty"`
}

type graphRequest uint8

const (
	graphOpen graphRequest = iota
	graphPrefetch
	graphRefresh
)

type chatGraphCache struct {
	sync.Mutex
	entries map[string]*graphEntry
}

type graphEntry struct {
	sync.Mutex
	dirty     atomic.Bool
	committed atomic.Bool
	writing   bool
	failed    bool
	data      *chatGraph
	targets   map[string]graphTarget
}

func (c *chatGraphCache) entry(chat string, create bool) *graphEntry {
	c.Lock()
	defer c.Unlock()
	if entry := c.entries[chat]; entry != nil || !create {
		return entry
	}
	if c.entries == nil {
		c.entries = make(map[string]*graphEntry)
	}
	if len(c.entries) >= 64 {
		for key := range c.entries {
			delete(c.entries, key)
			break
		}
	}
	e := new(graphEntry)
	c.entries[chat] = e
	return e
}

func (s *Server) invalidateChatGraph(ctx context.Context, conv generated.Conversation, msgs []generated.Message) {
	committed := slices.ContainsFunc(msgs, graphCommitRecorded)
	finished := conv.ParentConversationID == nil && slices.ContainsFunc(msgs, func(m generated.Message) bool {
		return m.Type == "agent" && isAgentEndOfTurn(&m)
	})
	for {
		id := conv.ConversationID
		root := conv.ParentConversationID == nil
		entry := s.graphs.entry(id, committed && root)
		if entry != nil {
			entry.dirty.Store(true)
			if s.streamPub != nil {
				s.streamPub.Broadcast(StreamResponse{ChatGraphChanged: id})
			}
			if committed && root {
				entry.committed.Store(true)
			}
			if finished && entry.committed.Swap(false) {
				go s.prewarmChatGraph(id)
			}
		}
		if root {
			return
		}
		parent, err := s.db.GetConversationByID(ctx, *conv.ParentConversationID)
		if err != nil {
			s.logger.Warn("graph ancestor", "error", err)
			return
		}
		conv = *parent
	}
}

func (s *Server) prewarmChatGraph(chat string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if !s.chatSpecificGraphsEnabled.Load() {
		return
	}
	if _, err := s.chatGraphSnapshot(ctx, chat, graphOpen); err != nil {
		s.logger.Warn("preparing chat graph", "chat", chat, "error", err)
	}
}

func (s *Server) handleChatGraph(w http.ResponseWriter, r *http.Request) {
	if !s.chatSpecificGraphsEnabled.Load() {
		http.NotFound(w, r)
		return
	}
	chat := r.URL.Query().Get("chat")
	if chat == "" {
		http.Error(w, "chat required", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	mode := graphOpen
	if r.Method == http.MethodPost {
		mode = graphRefresh
	} else if r.URL.Query().Has("prefetch") {
		mode = graphPrefetch
	}
	data, err := s.chatGraphSnapshot(ctx, chat, mode)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.Warn("read chat graph", "chat", chat, "error", err)
		http.Error(w, "Couldn't read this chat's Git history", 500)
		return
	}
	// Worktrees can change independently of chat messages or upstream refs.
	live := *data
	live.Working, err = s.graphWorkingTrees(ctx, chat, data.Graphs)
	if err != nil {
		if live.Notice != "" {
			live.Notice += " "
		}
		live.Notice += "Some checkout history could not be read."
		live.Version += "-partial"
	}
	if len(live.Working) != 0 {
		body, _ := json.Marshal(live.Working)
		live.Version += fmt.Sprintf("-%x", sha256.Sum256(body))[:17]
	}
	w.Header().Set("Cache-Control", "no-store")
	if live.Version == r.URL.Query().Get("version") {
		w.WriteHeader(204)
		return
	}
	writeJSON(w, http.StatusOK, &live)
}

func (s *Server) chatGraphSnapshot(ctx context.Context, chat string, mode graphRequest) (*chatGraph, error) {
	e := s.graphs.entry(chat, true)
	e.Lock()
	defer e.Unlock()
	if e.dirty.Swap(false) || mode == graphRefresh {
		e.failed = false
	} else if e.data != nil && e.data.NarrativeState != "waiting" {
		current := true
		for dir, old := range e.targets {
			if target, err := readGraphTarget(ctx, dir); err != nil || target != old {
				current = false
				break
			}
		}
		if current {
			return e.data, nil
		}
	}
	e.data = nil
	history, err := s.readGraphHistory(ctx, chat)
	if err != nil {
		return nil, err
	}
	data, targets, err := s.buildChatGraph(ctx, chat, history)
	if err != nil {
		return nil, err
	}
	if err := s.narrateGraph(ctx, chat, e, data, history, mode); err != nil {
		data.NarrativeState = "failed"
		s.logger.Warn("read graph narrative", "chat", chat, "error", err)
	}
	body, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	data.Version = fmt.Sprintf("%x", sha256.Sum256(body))[:16]
	e.data, e.targets = data, targets
	return data, nil
}

func (s *Server) buildChatGraph(ctx context.Context, chat string, history *graphHistory) (*chatGraph, map[string]graphTarget, error) {
	repos, missing := resolveGraphEvidence(ctx, history.evidence)
	data := &chatGraph{Unresolved: missing}
	targets := make(map[string]graphTarget)
	for _, repo := range repos {
		target, err := readGraphTarget(ctx, repo.dir)
		if err != nil {
			s.logger.Warn("read graph ref", "error", err)
			data.Notice = "Some upstream history was unavailable. Landing information may be incomplete."
		}
		targets[repo.dir] = target
		work, err := repo.commits(ctx, target, chat)
		if err != nil {
			s.logger.Warn("partial chat graph", "error", err)
			data.Notice = "Some Git history was unavailable. Changes and landings may be incomplete."
		}
		if len(work) == 0 {
			continue
		}
		graph, err := repo.draw(ctx, target, work)
		if err != nil {
			s.logger.Warn("draw chat graph", "error", err)
			if len(graph.Commits) == 0 {
				data.Notice = "Some Git history was unavailable. Changes and landings may be incomplete."
				continue
			}
			data.Notice = "Some commit details and change counts were unavailable."
		} else if graph.partial {
			data.Notice = "Some changes were too large to compare. Revisions and landings may be incomplete."
		}

		data.Graphs = append(data.Graphs, graph)
	}
	history.attachRuns(chat, data)
	return data, targets, ctx.Err()
}
