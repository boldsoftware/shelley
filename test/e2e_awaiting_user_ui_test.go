package test

import (
	"errors"
	"net/http"
	"strings"
	"syscall"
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
	e2e(t, useful(0), `With the awaiting-user-ui feature flag on (the test turned it on), the drawer shows whose move each conversation is. The viewport is 1280x900, where the drawer stays open. None of the conversations has been read. {{ASKED}} (slug {{ASKED_SLUG}}) replied and now waits on the user, while a background job it started still runs. {{WAITS}} (slug {{WAITS_SLUG}}) said it will carry on by itself, and nothing runs in it. {{TURN}}'s turn is still running. {{DONE}} replied and nothing runs in it. "The row of <id>" is ".conversation-item[data-conversation-id='<id>']"; "its mark" is the ".drawer-working-indicator" inside it, and "its time" the ".conversation-time" inside it. "The status" is ".status-bar-active". Call "answer" sends {{WAITS}} a message, to which it replies that it is done, and returns once the server has judged it the user's move. `+unreadFilter+drawerDirect+drawerSteps+`1. Navigate to /new and wait for data-testid "message-input". The Priority button is pressed, and there are no .conversation-group-header elements in the drawer list. 2. The row of {{ASKED}} has the class conversation-item-unread (allow 10s); it has no mark; its time is visible; the element with data-testid "conversation-running-work" inside it is visible. 3. The row of {{WAITS}} does not have the class conversation-item-unread; it has exactly 1 mark containing .activity-hourglass; its time is visible. 4. The row of {{TURN}} does not have the class conversation-item-unread; it has exactly 1 mark, which has the class activity-spinner; its time is visible. The spinner and {{WAITS}} hourglass have horizontal centers within 1px, and their times have right edges within 1px. 5. The row of {{DONE}} has the class conversation-item-unread and no mark. 6. Click the button "Search conversations...", open Activity and click the checkbox. Close Activity. 7. The rows of {{ASKED}}, {{WAITS}}, {{TURN}} and {{DONE}} are all visible. 8. Click the ".conversation-title" inside the row of {{WAITS}}. The URL becomes exactly /c/{{WAITS_SLUG}}. 9. Inside the status, data-testid "agent-thinking" is visible, there is exactly 1 ".activity-hourglass", and there is no ".status-ready". 10. Click the ".conversation-title" inside the row of {{ASKED}}. The URL becomes exactly /c/{{ASKED_SLUG}}. 11. Inside the status, ".status-ready" is visible and there is no element with data-testid "agent-thinking". 12. Click the ".conversation-title" inside the row of {{DONE}}. 13. Wait for the row of {{ASKED}} to lose the class conversation-item-unread. The row stays visible until re-sorted. Click the pressed "Priority" button. Read and the user's move, {{ASKED}} has now left the filter though its job still runs: the row of {{ASKED}} is not visible (assert_not_visible, which polls; do not sleep or eval). The row of {{WAITS}} is visible. 14. Call "answer" with timeout "40s" and no expect (it sends a message, so it must run once). 15. Without a reload, the row of {{WAITS}} follows the new verdict: its time is visible and it has the class conversation-item-unread. {{WAITS}} is still below {{TURN}} in the rendered list; the pressed "Priority" button now contains .pi-refresh. Click "Priority" again, and assert that {{WAITS}} is now above {{TURN}}.`, func(s *shelley) {
		s.viewport(1280, 900)
		// The running-work count is a full-row affordance.
		s.initScript(`localStorage.setItem("shelley-row-size", "full");`)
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

func TestE2EAwaitingUserUIRequestAndWaits(t *testing.T) {
	e2e(t, useful(0), `Shelley needs a decision but can continue other work. The viewport is 1280x900. "The row" is .conversation-item[data-conversation-id="{{ASK}}"]. "The other row" is .conversation-item[data-conversation-id="{{WAIT}}"]. `+drawerDirect+`
1. Navigate to /new. Wait for the row's button.input-trigger and button.parallel-wait containing .activity-hourglass. The other row has button.wait-trigger containing .activity-hourglass. The idle row is .conversation-item[data-conversation-id="{{IDLE}}"]. In all three rows the right edges of .conversation-time align within 1px. The horizontal centers of the two hourglass icons align within 1px. The input dot is to the left of the hourglass, which is left of the time. The idle row's .conversation-title is at least 40px wider than the row with both icons.
2. Click the other row's .wait-trigger. The .wait-details shows the actual agent message containing Server tests and Mobile review, and both named waits. There is no Show message button. The URL remains /new.
3. Click the row's .input-trigger. Wait for /c/{{ASK_SLUG}}. The .lit-reply contains Choose a day. No .wait-details popover is visible.
4. Click the .waiting-on-you .status button to dismiss. The row shows button.undo-request. Click it before the 7-second undo expires; the .input-trigger returns.
5. Click the other row's .conversation-title. Wait for /c/{{WAIT_SLUG}}. Click [data-testid="running-work-toggle"] and check .wait-reasons has exactly 2 li elements. Click the row's .conversation-title. Wait for /c/{{ASK_SLUG}}. The .lit-reply .waiting-on-you is visible.
6. Click .request-filter. Click Dismiss all and then .priority-actions .undo-request. The row's .input-trigger returns. Click .waiting-on-you .status button and move the pointer by hovering .request-filter. Allow 15s for the row to leave the filter (assert_not_visible). Click .request-filter to show all rows. The row still has a .wait-trigger containing .activity-hourglass but no .input-trigger.`, func(s *shelley) {
		s.device(drawerDevice(1280, 900))
		s.flag("awaiting-user", true)
		s.flag("awaiting-user-ui", true)
		ask := s.conversation("echo: Handoff: Choose a day\nWaiting on: Backup check", "")
		wait := s.conversation("echo: (still working)\nWaiting on: Server tests, Mobile review", "")
		idle := s.conversation("echo: All done", "")
		s.waitAwaiting(ask.ID, "user")
		s.waitAwaiting(wait.ID, "work")
		s.waitAwaiting(idle.ID, "user")
		s.v("IDLE", idle.ID)
		s.v("ASK", ask.ID)
		s.v("ASK_SLUG", ask.Slug)
		s.v("WAIT", wait.ID)
		s.v("WAIT_SLUG", wait.Slug)
	})
}

func TestE2EAwaitingUserUIOpenQuestion(t *testing.T) {
	e2e(t, useful(0), `The viewport is 1280x900. "The row" is .conversation-item[data-conversation-id="{{ASK}}"], and "the other row" is .conversation-item[data-conversation-id="{{OTHER}}"]. `+drawerDirect+`
1. Navigate to /new. Wait for both rows' .input-trigger buttons. Their horizontal centers and the right edges of their .conversation-time elements each align within 1px across rows.
2. Click the row's .input-trigger. Wait for /c/{{ASK_SLUG}}. The .lit-reply contains Choose a day. There is no .wait-details popover. Enter "echo: Friday" in the normal [data-testid="message-input"] composer and press Enter.
3. Wait for the transcript to contain Friday. The row's .input-trigger disappears and the other row's .input-trigger remains.`, func(s *shelley) {
		s.device(drawerDevice(1280, 900))
		s.flag("awaiting-user", true)
		s.flag("awaiting-user-ui", true)
		ask := s.conversation("echo: Input needed: Choose a day", "")
		other := s.conversation("echo: Input needed: Choose a time", "")
		s.waitAwaiting(ask.ID, "user")
		s.waitAwaiting(other.ID, "user")
		s.v("ASK", ask.ID)
		s.v("ASK_SLUG", ask.Slug)
		s.v("OTHER", other.ID)
	})
}

func TestE2EAwaitingUserUIArchive(t *testing.T) {
	e2e(t, useful(0), `The viewport is 1280x900. The finished row is .conversation-item[data-conversation-id="{{DONE}}"] and the other row is .conversation-item[data-conversation-id="{{OTHER}}"]. `+drawerDirect+`
1. Navigate to /c/{{DONE_SLUG}}. Click .archive-finished button. The same .archive-finished says Archived and its button says Undo. The finished row is still visible and the URL still ends in /c/{{DONE_SLUG}}.
2. Click Undo there. The button says Archive chat again. Click the other row's .conversation-title. Wait for /c/{{OTHER_SLUG}}. Click the finished row's .conversation-title to return.
3. Click .archive-finished button. Wait for Undo there. Click the other row's .conversation-title. Wait for /c/{{OTHER_SLUG}} and for the finished row to disappear. The other row stays visible.`, func(s *shelley) {
		s.device(drawerDevice(1280, 900))
		s.flag("awaiting-user", true)
		s.flag("awaiting-user-ui", true)
		done := s.conversation("echo: All done (finished)", "")
		other := s.conversation("echo: Still here", "")
		s.waitAwaiting(done.ID, "user")
		s.v("DONE", done.ID)
		s.v("DONE_SLUG", done.Slug)
		s.v("OTHER", other.ID)
		s.v("OTHER_SLUG", other.Slug)
	})
}

func TestE2EAwaitingUserUIBackgroundUpdate(t *testing.T) {
	e2e(t, useful(0), `A background result does not answer a question. The viewport is 1280x900. "The row" is .conversation-item[data-conversation-id="{{ASK}}"]. `+drawerDirect+`
1. Navigate to /c/{{OTHER_SLUG}}. Wait for the transcript to show "Other conversation". Call "ask" to post a long blocking question in a different chat. Wait for the row's .input-trigger and .parallel-wait containing .activity-hourglass.
2. Call "finish" to finish the background job. Wait for .parallel-wait to disappear. Click the row's .input-trigger.
3. Wait for the text "Noted: the background job finished." in the transcript. The single .lit-reply contains Choose a branch, not the job result. Without scrolling or clicking, wait until the entire .lit-reply .waiting-on-you is within the vertical bounds of .messages-container (compare their getBoundingClientRect top and bottom in JS, allowing 1px rounding). The .lit-reply is taller than .messages-container. There is no .archive-finished.
4. Click the .waiting-on-you .status button to dismiss. As soon as .undo-request appears reload the page, without waiting for Undo to expire. Wait for the job result text and the row. The row has no .input-trigger and the transcript has no .waiting-on-you.
5. Call "answer" to send a real user reply and verify stale dismissal handling. Wait for the .archive-finished button containing Archive chat. No .input-trigger or .waiting-on-you is present.`, func(s *shelley) {
		s.device(drawerDevice(1280, 900))
		s.flag("awaiting-user", true)
		s.flag("awaiting-user-ui", true)
		pipe := s.path("tests")
		s.check(syscall.Mkfifo(pipe, 0o600))
		c := s.conversation("bash-bg: read -r result < "+pipe, "")
		other := s.conversation("echo: Other conversation", "")
		s.v("OTHER_SLUG", other.Slug)
		s.call("ask", func() string {
			s.messageUserChat(c.ID, "echo: "+strings.Repeat("Review the release notes.\n\n", 60)+"Input needed: Choose a branch\nWaiting on: Tests")
			s.waitAwaiting(c.ID, "user")
			return "asked"
		})
		s.v("ASK", c.ID)
		var source int64
		s.call("finish", func() string {
			s.write(pipe, "passed\n")
			s.poll(15*time.Second, func() error {
				var chat struct {
					Messages []struct {
						TurnEnd *struct {
							Sequence int64 `json:"sequence_id"`
							Details  struct {
								Input int64 `json:"input_sequence_id"`
							} `json:"wait_details"`
						} `json:"turn_end"`
					} `json:"messages"`
				}
				s.api("GET", "/api/conversation/"+c.ID, nil, &chat)
				for _, m := range chat.Messages {
					if e := m.TurnEnd; e != nil && e.Details.Input > 0 && e.Sequence > e.Details.Input {
						source = e.Details.Input
						return nil
					}
				}
				return errors.New("no background verdict retaining the original question")
			})
			return "finished"
		})
		s.call("answer", func() string {
			s.messageUserChat(c.ID, "echo: Shipped the release branch (finished)")
			s.waitAwaiting(c.ID, "user")
			if status := s.postStatus("/api/conversation/"+c.ID+"/dismiss-input", map[string]any{"input_sequence_id": source, "undo": true}); status != http.StatusConflict {
				s.fail("undo of previous question returned %d, want 409", status)
			}
			return "answered"
		})
	})
}
