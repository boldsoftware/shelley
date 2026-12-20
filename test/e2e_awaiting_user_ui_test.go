package test

import (
	"errors"
	"testing"
	"time"
)

// waitAwaiting waits for the verdict on conversation id's last turn.
func (s *shelley) waitAwaiting(id, want string) {
	s.poll(15*time.Second, func() error {
		var snapshot struct {
			Conversations []struct {
				ID       string `json:"conversation_id"`
				Awaiting string `json:"awaiting"`
			} `json:"conversations"`
		}
		s.api("GET", "/api/conversations/snapshot", nil, &snapshot)
		for _, c := range snapshot.Conversations {
			if c.ID == id && c.Awaiting == want {
				return nil
			}
		}
		return errors.New("no such verdict on conversation " + id + " yet")
	})
}

func TestE2EAwaitingUserUIShowsWhoseMove(t *testing.T) {
	e2e(t, useful(0), `With the awaiting-user-ui feature flag on (the test turned it on), the drawer shows whose move each conversation is. The viewport is 1280x900, where the drawer stays open. None of the conversations has been read. {{ASKED}} (slug {{ASKED_SLUG}}) replied and now waits on the user, while a background job it started still runs. {{WAITS}} (slug {{WAITS_SLUG}}) said it will carry on by itself, and nothing runs in it. {{TURN}}'s turn is still running. {{DONE}} replied and nothing runs in it. "The row of <id>" is ".conversation-item[data-conversation-id='<id>']"; "its mark" is the ".drawer-working-indicator" inside it, and "its time" the ".conversation-time" inside it. "The status" is ".status-bar-active". Call "answer" sends {{WAITS}} a message, to which it replies that it is done, and returns once the server has judged it the user's move. `+unreadFilter+drawerDirect+drawerSteps+`1. Navigate to /new and wait for data-testid "message-input". 2. The row of {{ASKED}} has the class conversation-item-unread (allow 10s); it has no mark; its time is visible; the element with data-testid "conversation-running-work" inside it is visible. 3. The row of {{WAITS}} does not have the class conversation-item-unread; it has exactly 1 mark, which has the class activity-hourglass and whose title attribute is exactly "Still working: the agent expects to continue on its own"; it has no time (assert_count 0). 4. The row of {{TURN}} does not have the class conversation-item-unread; it has exactly 1 mark, which has the class activity-spinner; it has no time. 5. The row of {{DONE}} has the class conversation-item-unread and no mark. 6. Click the button "Search conversations...", open Activity and click the checkbox. Close Activity. 7. The rows of {{ASKED}}, {{WAITS}}, {{TURN}} and {{DONE}} are all visible. 8. Click the ".conversation-title" inside the row of {{WAITS}}. The URL becomes exactly /c/{{WAITS_SLUG}}. 9. Inside the status, data-testid "agent-thinking" is visible, there is exactly 1 ".activity-hourglass", and there is no ".status-ready". 10. Click the ".conversation-title" inside the row of {{ASKED}}. The URL becomes exactly /c/{{ASKED_SLUG}}. 11. Inside the status, ".status-ready" is visible and there is no element with data-testid "agent-thinking". 12. Click the ".conversation-title" inside the row of {{DONE}}. 13. Read and the user's move, {{ASKED}} has left the filter though its job still runs: the row of {{ASKED}} is not visible (assert_not_visible, which polls; do not sleep or eval). The row of {{WAITS}} is visible. 14. Call "answer" with timeout "40s" and no expect (it sends a message, so it must run once). 15. Without a reload, the row of {{WAITS}} follows the new verdict: it has no mark (assert_count 0), its time is visible, and it has the class conversation-item-unread.`, func(s *shelley) {
		s.viewport(1280, 900)
		s.flag("awaiting-user", true)
		s.flag("awaiting-user-ui", true)
		// What comes after the user's first listing is unread.
		s.api("GET", "/api/conversations", nil, nil)
		asked := s.conversation("bash-bg: sleep 600", "")
		waits := s.conversation("echo: Deploying. I'll look again in ten minutes (still working)", "")
		done := s.conversation("echo: All done", "")
		var turn struct {
			ID string `json:"conversation_id"`
		}
		s.api("POST", "/api/conversations/new", map[string]any{"message": "delay: 600", "model": "predictable", "cwd": s.cwd}, &turn)
		s.waitConversationWorking(turn.ID, true)
		s.waitAwaiting(asked.ID, "user")
		s.waitAwaiting(waits.ID, "work")
		s.waitAwaiting(done.ID, "user")
		s.call("answer", func() string {
			s.api("POST", "/api/conversation/"+waits.ID+"/chat", map[string]any{"message": "echo: Deployed", "model": "predictable"}, nil)
			s.waitAwaiting(waits.ID, "user")
			return "answered"
		})
		s.v("ASKED", asked.ID)
		s.v("ASKED_SLUG", asked.Slug)
		s.v("WAITS", waits.ID)
		s.v("WAITS_SLUG", waits.Slug)
		s.v("TURN", turn.ID)
		s.v("DONE", done.ID)
	})
}
