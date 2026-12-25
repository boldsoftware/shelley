package test

import (
	"net/http"
	"testing"
)

func TestE2EProgressiveHistory(t *testing.T) {
	e2e(t, useful(1), `Navigate to /c/{{SLUG}}. Wait for [data-testid="older-messages-sentinel"] to exist.
Open "Conversation table of contents". Wait for the .toc-entry-user containing "Turn 1:".
Before clicking that entry, call "outlines" and assert 1, then call "transcripts" and assert 0.
Click that entry.
The TOC should stay open, the URL should become /c/{{SLUG}}#{{FRAGMENT}}, and the top of
[data-message-id="{{FIRST}}"] should be inside the .messages-container viewport.
Click the .toc-entry-user containing "Turn 10:". Wait for the URL hash to change,
then press Escape and reopen the TOC.
The .toc-entry-user with aria-current="location" should contain "Turn 10:" and be
inside the .toc-popover-list viewport. Scroll .messages-container to the bottom.
The .toc-entry-bottom should become aria-current="location" and be visible in the list.`, func(s *shelley) {
		s.pageFlag("progressive-history-loading", true)
		c := s.loremipsum("medium")
		body := s.conversationBody(c.ID)
		path := "/api/conversation/" + c.ID
		outlines, transcripts := s.counter("outlines"), s.counter("transcripts")
		s.route("GET "+path+"/outline", func(w http.ResponseWriter, r *http.Request) {
			outlines.Add(1)
			s.pass.ServeHTTP(w, r)
		})
		s.route("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			if !r.URL.Query().Has("tail") {
				transcripts.Add(1)
			}
			s.pass.ServeHTTP(w, r)
		})
		first := ""
		for _, m := range messagesOf(body) {
			if m["type"] == "user" {
				first = m["message_id"].(string)
				break
			}
		}
		if len(first) < 8 {
			s.fail("conversation has no user message")
		}
		s.v("SLUG", c.Slug)
		s.v("FIRST", first)
		s.v("FRAGMENT", messageFragment(first))
	})
}
