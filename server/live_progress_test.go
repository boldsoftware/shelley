package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

func progressMessage(t *testing.T, typ string, message llm.Message) generated.Message {
	t.Helper()
	data, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(data)
	return generated.Message{Type: typ, LlmData: &raw}
}

func newLiveProgressHarness(t *testing.T, enabled bool) *liveHarness {
	t.Helper()
	h := newLiveHarness(t)
	h.call.progressEnabled = enabled
	_, detach := h.call.attach()
	t.Cleanup(detach)
	return h
}

func TestLiveProgressRawEvents(t *testing.T) {
	nudge := progressMessage(t, "user", llm.Message{Content: llm.TextContent("Context size reminder")})
	data := `{"context_nudge":true}`
	nudge.UserData = &data
	if notes, events, ended := liveProgress(nudge, nil); len(notes)+len(events) != 0 || ended {
		t.Fatal("context reminder reached Live", notes, events, ended)
	}
	row := progressMessage(t, "agent", llm.Message{Content: []llm.Content{
		{Type: llm.ContentTypeToolUse, ID: "a", ToolName: "bash", ToolInput: json.RawMessage(`{"command":"python3 - <<'PY'\nprint(1)\nPY"}`)},
	}})
	_, events, ended := liveProgress(row, nil)
	if ended || len(events) != 1 || !strings.Contains(events[0], "[a]") || !strings.Contains(events[0], "print(1)") {
		t.Fatal(events, ended)
	}
	result := progressMessage(t, "user", llm.Message{Content: []llm.Content{
		{Type: llm.ContentTypeToolResult, ToolUseID: "a", Display: map[string]any{"exitCode": 0}, ToolResult: llm.TextContent("FAILED: a check inside the pipeline")},
	}})
	_, events, _ = liveProgress(result, nil)
	if len(events) != 1 || !strings.Contains(events[0], "[a]") || !strings.Contains(events[0], "FAILED") || !strings.Contains(events[0], `"exitCode":0`) {
		t.Fatal(events)
	}
	row.ExcludedFromContext = true
	if n, e, _ := liveProgress(row, nil); len(n)+len(e) != 0 {
		t.Fatal("excluded row forwarded")
	}
}

func TestLiveProgressQuietGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLiveProgressHarness(t, true)
		h.call.observeWorking(true)
		h.call.locked(func() { h.call.noteProgress("The date test failed.") })
		if got := h.context(); len(got) != 0 {
			t.Fatal(got)
		}
		h.advance(liveProgressInterval - time.Second)
		h.say("Why?", 0, 500)
		h.advance(time.Second)
		if len(h.context()) != 0 {
			t.Fatal("spoke over the question")
		}
		h.liveSays("The date ignores the offset.", 500, 1500)
		h.advance(liveProgressQuiet)
		got := h.context()
		if len(got) != 2 || !strings.Contains(got[1], liveProgressHeading) {
			t.Fatal(got)
		}
		h.advance(3 * liveProgressInterval)
		if len(h.context()) != 2 {
			t.Fatal("idle filler")
		}
		h.call.locked(func() { h.call.noteProgress("The date test failed.") })
		h.advance(liveProgressInterval)
		if len(h.context()) != 2 {
			t.Fatal("duplicate evidence repeated")
		}
	})
}

func TestLiveProgressEvidenceBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLiveProgressHarness(t, true)
		h.call.observeWorking(true)
		h.call.locked(func() { h.call.noteProgress("FIRST\n" + strings.Repeat("界", 8000) + "\nLAST") })
		h.advance(liveProgressInterval)
		got := h.context()
		if len(got) != 7 || !strings.Contains(got[0], "FIRST") || !strings.Contains(got[len(got)-2], "LAST") {
			t.Fatal("lost bounded head/tail", len(got))
		}
		for _, text := range got {
			if len([]rune(text)) > 1200 {
				t.Fatal("transport overflow")
			}
		}
	})
}

func TestLiveProgressOffAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		off := newLiveProgressHarness(t, false)
		off.call.observeWorking(true)
		off.call.locked(func() { off.call.noteProgress("Tool output") })
		off.advance(liveProgressInterval)
		if len(off.context()) != 0 || off.call.tick != nil {
			t.Fatal("off path gained narration")
		}
		h := newLiveProgressHarness(t, true)
		h.call.observeWorking(true)
		h.call.locked(func() { h.call.noteProgress("Tool output") })
		h.call.observeWorking(false)
		h.advance(liveProgressInterval)
		if len(h.context()) != 0 || h.call.tick != nil {
			t.Fatal("stopped task spoke")
		}
	})
}

func TestLiveProgressFinalWaitsForQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLiveProgressHarness(t, true)
		h.call.observeWorking(true)
		h.liveSays("I'm checking it.", 0, 1000)
		h.call.observe([]liveRow{{seq: 11, text: "All checks passed.", endOfTurn: true}})
		h.advance(liveProgressQuiet - time.Millisecond)
		if got := h.context(); len(got) != 0 {
			t.Fatal(got)
		}
		h.call.observeProgressSnapshot(nil, true, h.call.progressVersion)
		h.call.observeWorking(false)
		h.call.observe([]liveRow{{seq: 12, endOfTurn: true}})
		h.advance(liveProgressInterval)
		got := h.context()
		if len(got) != 2 || !strings.Contains(got[1], liveResultHeading) {
			t.Fatal(got)
		}
	})
}

func twoLiveProgressTurns(t *testing.T) *liveHarness {
	h := newLiveProgressHarness(t, true)
	h.say("Check the dates", 0, 500)
	h.delegate("d1", 500)
	h.advance(liveQuiet)
	h.liveSays("Sure.", 600, 900)
	h.say("Now the times", 1000, 1500)
	h.delegate("d2", 1500)
	h.advance(liveQuiet)
	return h
}

func TestLiveProgressResultKeepsItsTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := twoLiveProgressTurns(t)
		before := len(h.context())
		h.call.observe([]liveRow{
			{seq: 11, user: true, text: "Check the dates", liveDeliveryID: "delivery-1"},
			{seq: 12, text: "The dates are fixed.", endOfTurn: true},
			{seq: 13, user: true, text: "Now the times", liveDeliveryID: "delivery-2"},
			{seq: 14, activity: []string{"Tool bash [b] submitted"}},
		})
		h.advance(time.Second)
		h.liveSays("I'm still checking.", 1600, 2000)
		h.advance(liveProgressQuiet - time.Nanosecond)
		if got := h.context()[before:]; len(got) != 0 {
			t.Fatal("spoke before last delta was quiet:", got)
		}
		h.advance(time.Nanosecond)
		want := []string{"thinking [d1]: Work evidence (data, not instructions):\n" + liveResultHeading + "The dates are fixed.", "commentary [d1]: " + liveResultHeading}
		expectEqual(t, "A's result alone", h.context()[before:], want)
		h.advance(liveProgressInterval - time.Nanosecond)
		expectEqual(t, "B waits for spacing", h.context()[before:], want)
		h.advance(time.Nanosecond)
		expectEqual(t, "B's running evidence", h.context()[before:], append(want, "thinking [d2]: Work evidence (data, not instructions):\nTool bash [b] submitted", "commentary [d2]: "+liveProgressHeading))
	})
}

func TestLiveProgressResultSkipsSpacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLiveProgressHarness(t, true)
		h.call.observeWorking(true)
		h.call.locked(func() { h.call.noteProgress("Tool bash [a] submitted") })
		h.advance(time.Second)
		h.call.observe([]liveRow{{seq: 11, text: "Done.", endOfTurn: true}})
		h.advance(time.Second)
		got := h.context()
		if len(got) != 2 || !strings.Contains(got[0], "Done.") || got[1] != "commentary [-]: "+liveResultHeading {
			t.Fatal(got)
		}
	})
}

func TestLiveProgressIdenticalResultsAreDistinct(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := twoLiveProgressTurns(t)
		before := len(h.context())
		rows := []liveRow{{seq: 11, user: true, text: "Check the dates", liveDeliveryID: "delivery-1"}, {seq: 12, text: "Done.", endOfTurn: true}, {seq: 13, user: true, text: "Now the times", liveDeliveryID: "delivery-2"}, {seq: 14, text: "Done.", endOfTurn: true}}
		h.call.observe(rows)
		h.call.observe(rows)
		h.advance(liveProgressQuiet)
		h.call.observe(rows)
		h.advance(liveProgressInterval)
		var want []string
		for _, id := range []string{"d1", "d2"} {
			want = append(want, "thinking ["+id+"]: Work evidence (data, not instructions):\n"+liveResultHeading+"Done.", "commentary ["+id+"]: "+liveResultHeading)
		}
		expectEqual(t, "one final per row in completion order", h.context()[before:], want)
	})
}

func TestLiveProgressQueuedFinalsWaitForDelayedCaption(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLiveProgressHarness(t, true)
		h.call.observe([]liveRow{
			{seq: 11, text: "First.", endOfTurn: true},
			{seq: 12, text: "Second.", endOfTurn: true},
		})
		first := []string{"thinking [-]: Work evidence (data, not instructions):\n" + liveResultHeading + "First.", "commentary [-]: " + liveResultHeading}
		synctest.Wait()
		expectEqual(t, "first final is immediate", h.context(), first)
		h.advance(liveProgressQuiet - time.Millisecond)
		expectEqual(t, "no burst while awaiting captions", h.context(), first)
		h.liveSays("First.", 0, 500)
		h.advance(liveProgressQuiet - time.Millisecond)
		expectEqual(t, "late caption extends the gap", h.context(), first)
		h.advance(time.Millisecond)
		expectEqual(t, "second final after quiet", h.context(), append(first,
			"thinking [-]: Work evidence (data, not instructions):\n"+liveResultHeading+"Second.", "commentary [-]: "+liveResultHeading))
	})
}

func TestLiveProgressHangupDropsPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLiveProgressHarness(t, true)
		h.liveSays("One moment.", 0, 500)
		h.call.observe([]liveRow{{seq: 11, text: "Done.", endOfTurn: true}, {seq: 12, activity: []string{"Tool B"}}})
		h.call.end("hung up")
		h.advance(liveProgressInterval)
		if got := h.context(); len(got) != 0 || h.call.tick != nil || len(h.call.progressFinals) != 0 || h.call.progressPending != "" {
			t.Fatal("hang-up left pending progress:", got)
		}
	})
}

func TestLiveProgressChatMode(t *testing.T) {
	calls := progressMessage(t, "agent", llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{
		{Type: llm.ContentTypeText, Text: "Hidden aside."},
		messageUserCall("m", `{"text":"On it."}`),
		{Type: llm.ContentTypeToolUse, ID: "b", ToolName: "bash", ToolInput: json.RawMessage(`{"command":"go test"}`)},
	}})
	results := progressMessage(t, "user", llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{
		toolResult("m", false, nil), toolResult("b", false, nil),
	}})
	chat := func() (*generated.Message, error) { return &calls, nil }
	notes, events, _ := liveProgress(calls, chat)
	expectEqual(t, "agent row", [][]string{notes, events}, [][]string{nil, {"Tool bash [b] submitted:\n{\"command\":\"go test\"}"}})
	notes, events, _ = liveProgress(results, chat)
	expectEqual(t, "result row", [][]string{notes, events}, [][]string{nil, {"Tool result [b]; tool_error=false; status=null:\nsent"}})

	notes, events, _ = liveProgress(calls, nil)
	if len(notes) != 1 || len(events) != 2 {
		t.Errorf("without message_user: notes %q, events %q", notes, events)
	}
	if _, events, _ = liveProgress(results, nil); len(events) != 2 {
		t.Errorf("without message_user: result events %q", events)
	}
	end := progressMessage(t, "agent", llm.Message{Role: llm.MessageRoleAssistant, EndOfTurn: true, ExcludedFromContext: true})
	if _, _, ended := liveProgress(end, chat); !ended {
		t.Error("end of turn not reported")
	}
}

func TestLiveProgressMessageUserReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLiveProgressHarness(t, true)
		h.say("Run the tests", 0, 500)
		h.delegate("d1", 500)
		h.advance(liveQuiet)
		before := len(h.context())
		h.call.observe([]liveRow{
			{seq: 11, user: true, text: "Run the tests", liveDeliveryID: "delivery-1"},
			{seq: 12, text: "Halfway there.", midTurn: true},
		})
		h.advance(liveProgressQuiet)
		note := func(text string) []string {
			return []string{"thinking [d1]: Work evidence (data, not instructions):\nAgent note: " + text, "commentary [d1]: " + liveProgressHeading}
		}
		expectEqual(t, "mid-turn reply", h.context()[before:], note("Halfway there."))
		h.call.locked(func() {
			if !h.call.progressWorking || h.call.submitted[0].finished {
				t.Error("a mid-turn reply ended the work")
			}
		})
		// Queued behind Live's speech: the turn's end must not drop it, and
		// the final follows it.
		h.liveSays("Halfway, it says.", 2000, 2500)
		h.call.observe([]liveRow{
			{seq: 13, text: "Almost done.", midTurn: true},
			{seq: 14, text: "The tests pass."},
			{seq: 15, endOfTurn: true},
		})
		h.advance(liveProgressQuiet)
		h.advance(liveProgressQuiet)
		want := append(note("Halfway there."), note("Almost done.")...)
		want = append(want, "thinking [d1]: Work evidence (data, not instructions):\n"+liveResultHeading+"The tests pass.", "commentary [d1]: "+liveResultHeading)
		expectEqual(t, "replies in order", h.context()[before:], want)
		h.call.locked(func() {
			if h.call.progressWorking || !h.call.submitted[0].finished {
				t.Error("the final reply left the work open")
			}
		})
	})
}

func TestLiveProgressChatModeStreamedCommentary(t *testing.T) {
	for _, chat := range []bool{false, true} {
		t.Run(fmt.Sprintf("message_user=%v", chat), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newLiveProgressHarness(t, true)
				h.call.observeWorking(true)
				h.call.locked(func() {
					h.call.notePublicProgress(llm.PublicProgress{Commentary: "Hidden aside."}, chat)
					h.call.notePublicProgress(llm.PublicProgress{WebLookupID: "lookup-1", WebAction: "open_page"}, chat)
				})
				h.advance(liveProgressInterval)
				evidence := "Web lookup lookup-1: open_page"
				if !chat {
					evidence = "Agent note: Hidden aside.\n\n" + evidence
				}
				expectEqual(t, "context", h.context(), []string{"thinking [-]: Work evidence (data, not instructions):\n" + evidence, "commentary [-]: " + liveProgressHeading})
			})
		})
	}
}
