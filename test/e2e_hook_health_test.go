package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// Ported from ui/e2e/hook-health.spec.ts.

// hookHealth is the end-of-turn hook's health as the server streams it.
type hookHealth struct {
	EpisodeID      int    `json:"episode_id"`
	Revision       int    `json:"revision"`
	Active         bool   `json:"active"`
	Dismissed      bool   `json:"dismissed"`
	Failures       int    `json:"failures"`
	LastFailureAt  string `json:"last_failure_at"`
	ConversationID string `json:"conversation_id"`
}

// hookFailed is a failing hook's health, as the spec's failed() made it.
func hookFailed() hookHealth {
	return hookHealth{
		EpisodeID:      1,
		Revision:       1,
		Active:         true,
		Failures:       1,
		LastFailureAt:  "2026-11-14T23:00:00Z",
		ConversationID: "hook-chat",
	}
}

// hookHealthy is a healthy hook's health at a revision.
func hookHealthy(revision int) hookHealth {
	return hookHealth{Revision: revision}
}

// hookState is the health a test streams, which its calls change.
type hookState struct {
	mu      sync.Mutex
	current hookHealth
}

func (st *hookState) get() hookHealth {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.current
}

func (st *hookState) set(h hookHealth) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.current = h
}

// hookStream answers every /api/stream2 connection with the current health,
// then a heartbeat; the body ends at once, so the page reconnects about a
// second later. window.__hookFrames counts the stream messages carrying
// hook health that the page has handled since it loaded (counted after
// its own handlers and their rendering ran).
func (s *shelley) hookStream(initial hookHealth) *hookState {
	st := &hookState{current: initial}
	s.initScript(`window.__hookFrames = 0;
const HookNativeEventSource = window.EventSource;
window.EventSource = class extends HookNativeEventSource {
  constructor(...args) {
    super(...args);
    this.addEventListener('message', (event) => {
      if (String(event.data).includes('"hook_health"')) setTimeout(() => { window.__hookFrames++; }, 0);
    });
  }
};`)
	s.route("/api/stream2", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, frame := range []any{map[string]any{"hook_health": st.get()}, map[string]any{"heartbeat": true}} {
			fmt.Fprintf(w, "data: %s\n\n", mustJSON(frame))
		}
	})
	return st
}

// hookStates gives the test a call for each named health.
func (s *shelley) hookStates(st *hookState, states map[string]hookHealth) {
	for name, h := range states {
		s.call(name, func() string {
			st.set(h)
			return "set"
		})
	}
}

func TestE2EHookHealthMobileLayout(t *testing.T) {
	e2e(t, useful(0), `End-of-turn hook notice fits narrow and wide screens. The stream reports a failing hook; calls "1 failure" and "111 failures" change the count. "Check the notice" means the notice [data-testid="hook-health-notice"] is visible and eval document.querySelector('[data-testid="hook-health-notice"]').scrollWidth <= document.querySelector('[data-testid="hook-health-notice"]').clientWidth gives "true". 1. Call "1 failure", navigate to /new, and check the notice. 2. Click its "Details" button; the popover should contain "Consecutive failures" and "1", and "Troubleshoot this hook in a new chat" should be visible. 3. Call "111 failures", navigate to /new, and check the notice. 4. Click its "Details" button; the popover should contain "111". 5. Set the viewport to 390x844. 6. Call "1 failure", navigate to /new, and check the notice. 7. Call "111 failures", navigate to /new, and check the notice. 8. Set the viewport to 1280x844; check the notice and eval getComputedStyle(document.querySelector('[data-testid="hook-health-notice"]')).display with expect "flex".`, func(s *shelley) {
		s.viewport(320, 844)
		st := s.hookStream(hookFailed())
		many := hookFailed()
		many.Failures = 111
		s.hookStates(st, map[string]hookHealth{"1 failure": hookFailed(), "111 failures": many})
	})
}

func TestE2EHookHealthEpisodes(t *testing.T) {
	e2e(t, useful(0), `End-of-turn hook health aggregates failures, recovers, dismisses one episode, and re-arms. The page's live stream (/api/stream2) reports the end-of-turn hook's health; it starts healthy, and each of these calls sets what later page loads see: "fail" (episode 1, 1 failure), "fail 111 times" (episode 1, 111 failures), "recover" (healthy), "fail in episode 2" (episode 2, 1 failure), "fail again dismissed" (episode 2, 2 failures, already dismissed), "recover again" (healthy), "fail in episode 3" (episode 3, 1 failure). Dismissing is faked: the first dismiss request fails with HTTP 500, later ones succeed and mark the episode dismissed; call "dismiss attempts" returns how many dismiss requests the page made (or an error if one did not name the current episode). There are two conversations, /c/{{SLUG}} and /c/{{OTHER}}. "The notice" is the element with data-testid "hook-health-notice". window.__hookFrames counts the stream messages with hook health the page has handled since it loaded: "the notice is absent" means first wait until eval window.__hookFrames >= 1 gives true (so the page has heard the stream), then there must be exactly 0 notices. Perform the steps in order. 1. Navigate to /c/{{SLUG}}. 2. The notice is absent. 3. Call "fail", reload the page, and the notice should be visible (allow 30s). 4. The element with data-testid "hook-health-title" should have exactly the text "Hook end-of-turn failed". 5. Click the notice's "Details" button; the popover should contain "Consecutive failures" and "1". 6. Call "fail 111 times" and reload. 7. Click the notice's "Details" button; the popover should contain "111". 8. There must be exactly 1 notice. 9. Call "recover" and reload. 10. The notice is absent (allow 30s for the count). 11. Call "fail in episode 2" and reload. 12. The notice should be visible (allow 30s); click its "Details" button and verify the popover contains "1". 13. The warning is global, not attached to the current conversation: navigate to /c/{{OTHER}}; the notice should be visible. 14. Call "dismiss attempts": it must return exactly "0". 15. Click the element with data-testid "hook-health-dismiss". 16. Call "dismiss attempts" until it returns exactly "1". 17. The notice should still be visible. 18. Click the element with data-testid "hook-health-dismiss" again. 19. Call "dismiss attempts" until it returns exactly "2". 20. There must then be exactly 0 notices. 21. Reload: the notice is absent. 22. Call "fail again dismissed" and reload: the notice is absent. 23. Call "recover again" and reload: the notice is absent. 24. Call "fail in episode 3" and reload. 25. The notice should be visible (allow 30s); click its "Details" button and verify the popover contains "1".`, func(s *shelley) {
		st := s.hookStream(hookHealthy(0))
		fail111 := hookFailed()
		fail111.Revision, fail111.Failures = 2, 111
		episode2 := hookFailed()
		episode2.EpisodeID = 2
		again := hookFailed()
		again.EpisodeID, again.Revision, again.Failures, again.Dismissed = 2, 4, 2, true
		episode3 := hookFailed()
		episode3.EpisodeID = 3
		s.hookStates(st, map[string]hookHealth{
			"fail":                 hookFailed(),
			"fail 111 times":       fail111,
			"recover":              hookHealthy(3),
			"fail in episode 2":    episode2,
			"fail again dismissed": again,
			"recover again":        hookHealthy(5),
			"fail in episode 3":    episode3,
		})
		s.v("SLUG", s.conversation("echo: hook health", "").Slug)
		s.v("OTHER", s.conversation("echo: another chat", "").Slug)
		var mu sync.Mutex
		attempts := 0
		bad := ""
		s.route("POST /api/hooks/end-of-turn/dismiss", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			current := st.get()
			var body map[string]any
			json.Unmarshal(readBody(r), &body)
			if want := map[string]any{"episode_id": float64(current.EpisodeID)}; mustJSON(body) != mustJSON(want) {
				bad = fmt.Sprintf("dismiss body %s, want %s", mustJSON(body), mustJSON(want))
			}
			attempts++
			if attempts == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, "failed")
				return
			}
			current.Revision++
			current.Dismissed = true
			st.set(current)
			writeJSON(w, current)
		})
		s.call("dismiss attempts", func() string {
			mu.Lock()
			defer mu.Unlock()
			if bad != "" {
				return bad
			}
			return fmt.Sprint(attempts)
		})
	})
}

func TestE2EHookHealthTroubleshoot(t *testing.T) {
	e2e(t, useful(0), `Hook troubleshooting opens a new unsent draft without losing the current composer. The stream reports a failing end-of-turn hook. Call "sent chats" counts POSTs to /api/conversations/new and paths ending in /chat. 1. Navigate to /c/{{SLUG}}. 2. The notice [data-testid="hook-health-notice"] should be visible. 3. Fill [data-testid="message-input"] with "keep my current unsent note". 4. Click the notice's "Details" button, then click "Troubleshoot this hook in a new chat". 5. The page should leave /c/{{SLUG}}. 6. The message input should contain "end-of-turn" and be editable; there should be no user messages in the new chat. 7. Call "sent chats" with expect "0". 8. Navigate back to /c/{{SLUG}}. 9. The input value must be exactly "keep my current unsent note".`, func(s *shelley) {
		s.hookStream(hookFailed())
		s.v("SLUG", s.conversation("echo: diagnose hook", "").Slug)
		s.call("sent chats", func() string {
			n := 0
			for _, req := range s.requestLog() {
				if strings.HasPrefix(req, "POST /api/conversations/new") || (strings.HasPrefix(req, "POST ") && strings.Contains(req, "/chat")) {
					n++
				}
			}
			return fmt.Sprint(n)
		})
	})
}
