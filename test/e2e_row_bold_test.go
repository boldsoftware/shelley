package test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
)

// Ported from ui/e2e/workspace.spec.ts.

func TestE2ERowBoldOnceAgentStops(t *testing.T) {
	steps := `1. Navigate to /new. `
	for i, step := range []string{
		`The row should be visible.`,
		`Call "ready".`,
		`The bold row should become visible.`,
		`The title's computed font-weight should be "700".`,
		`Call "delay".`,
		`The row's ".working-indicator" should become visible.`,
		`There should be exactly 0 bold rows.`,
		`The title's computed font-weight must not be "700".`,
		`The row should come to hold exactly 0 ".working-indicator" elements (allow up to 15s).`,
		`The bold row should be visible.`,
		`The title's computed font-weight should be "700".`,
		`Click the row.`,
		`The row should come to have aria-current "page".`,
		`There should be exactly 0 bold rows.`,
		`The title's computed font-weight must not be "700".`,
	} {
		steps += fmt.Sprintf("%d. %s ", 2+i, step)
	}
	e2e(t, useful(0), `A row turns bold, unread, only once its agent stops working in stock Shelley. The server runs in stock Shelley, with the conversation {{CONV_ID}}, which can message the user. Call "ready" has its agent message the user "Ready" and end its turn; call "delay" sends it a message its agent works on for 3 seconds. "The row" is ".conversation-item[data-conversation-id=\"{{CONV_ID}}\"]", "the bold row" is ".conversation-item-unread[data-conversation-id=\"{{CONV_ID}}\"]", and "the title" is the row's ".conversation-title". Perform the steps in order. `+steps, func(s *shelley) {
		s.viewport(1280, 900)
		c := s.conversationWith(map[string]any{
			"message": "Hello", "model": "predictable", "cwd": s.cwd,
			"conversation_options": map[string]any{"tool_overrides": map[string]any{"message_user": "on"}},
		}, "")
		s.v("CONV_ID", c.ID)
		chat := func(message string) {
			s.api("POST", "/api/conversation/"+c.ID+"/chat", map[string]any{"message": message, "model": "predictable"}, nil)
		}
		s.call("ready", func() string {
			chat(`message_user: {"text":"Ready","end_turn":true}`)
			return "sent"
		})
		s.call("delay", func() string {
			chat("delay: 3")
			return "sent"
		})
	})
}

func TestE2EOpeningChatClearsBoldAcrossBrowsers(t *testing.T) {
	e2e(t, useful(0), `Opening a chat clears its bold title across browsers and keeps the open row quiet. The server has the conversation {{CONV_ID}}. Call "reply" sends it a message its agent answers; call "another" starts another conversation, {{OTHER}}, and waits for its reply. The page's first read receipt for {{CONV_ID}} (a request to /api/conversation/{{CONV_ID}}/read) is held at the server until call "release"; call "read requested" says whether it has arrived ("true" or "false"). Besides the main tab there is a second browser window, the tab named "observer", a desktop: steps say which tab they act on, and the rest act on the main tab. "The row" is "[data-conversation-id=\"{{CONV_ID}}\"]" and "the bold row" is ".conversation-item-unread[data-conversation-id=\"{{CONV_ID}}\"]". Perform the steps in order. 1. Open the observer tab by navigating it to /new. 2. Set the observer tab's viewport to width 1280, height 900, scale 1, not mobile, no touch. 3. Navigate the observer tab to /new again, so it loads as a desktop. 4. In the observer tab, the row should be visible. 5. Set the main tab's viewport to width 1280, height 900 (only width and height). 6. Navigate the main tab to /new. 7. In the main tab, the row should be visible. 8. Call "reply". 9. In the observer tab, the bold row should become visible. 10. In the main tab, the bold row should become visible. 11. In the main tab, click the row. 12. Call "read requested" until it returns "true" (the receipt is now held). 13. In the main tab, the row should have aria-current "page". 14. In the main tab, there should be exactly 0 bold rows. 15. In the observer tab, the bold row should still be visible. 16. Call "release". 17. In the observer tab, there should come to be exactly 0 bold rows. 18. Call "another". 19. Reload the observer tab by navigating it to /new. 20. In the observer tab, ".conversation-item-unread[data-conversation-id=\"{{OTHER}}\"]" should be visible. 21. In the observer tab, the row should be visible. 22. In the observer tab, there must be exactly 0 matches of the bold row's selector (the row of {{OTHER}} stays bold).`, func(s *shelley) {
		c := s.conversation("echo: first visit", "")
		s.v("CONV_ID", c.ID)
		requested := s.signal("read requested")
		release := s.gate("release")
		var held atomic.Bool
		s.route("/api/conversation/"+c.ID+"/read", func(w http.ResponseWriter, r *http.Request) {
			if held.CompareAndSwap(false, true) {
				requested.Store(true)
				if !release.wait(r) {
					return
				}
			}
			s.pass.ServeHTTP(w, r)
		})
		s.call("reply", func() string {
			s.api("POST", "/api/conversation/"+c.ID+"/chat", map[string]any{"message": "echo: ready for review", "model": "predictable"}, nil)
			return "sent"
		})
		s.call("another", func() string {
			s.v("OTHER", s.conversation("echo: another unread chat", "").ID)
			return "started"
		})
	})
}
