package server

import "testing"

func TestGraphExcerpts(t *testing.T) {
	rows := []graphDrawn{{OID: "aaa11111", Main: true, Subject: "Fix scrolling"}, {OID: "bbb22222", Subject: "Fix scrolling", recorded: 3, Same: true, MatchOID: "aaa11111"}}
	g := chatGraph{Graphs: []graphDrawing{{Commits: rows}}}
	turns := []graphSource{{ID: "q", Text: "Why is it slow?", userSeq: 1, AnswerID: "early", Answer: "No results yet."}, {ID: "late", userSeq: 4, Text: "Try again please", AnswerID: "run", Answer: "All tests passed on bbb22222.\n**Stalls fell from 27 to zero.**"}}
	in := g.graphInput(turns)
	picks := graphPicks{Quotes: map[string]int{"aaa11111": 1, "bbb22222": 3}, Findings: []int{4, 5, 5}}
	g.applyPicks(in, picks)
	if rows[0].Quote == nil || rows[0].Quote.ID != "q" || rows[1].Quote != nil || rows[0].Result != nil || rows[1].Result == nil || rows[1].Result.ID != "run" {
		t.Fatalf("misplaced evidence: %+v", rows)
	}
	if len(g.Investigation) != 1 || g.Investigation[0].Text != "Stalls fell from 27 to zero." {
		t.Fatalf("preview: %+v", g.Investigation)
	}
}

func TestGraphIncrementalNarrative(t *testing.T) {
	g := new(chatGraph)
	turns := []graphSource{{ID: "q", Text: "Why is it slow?", AnswerID: "a", Answer: "Still slow."}}
	in := g.graphInput(turns)
	saved := savedGraphNarrative{Fingerprint: in.key("model", 2), Through: 2, Picks: graphPicks{Findings: []int{2}}}
	if _, current := in.resume("model", saved); !current {
		t.Fatal("unchanged graph")
	}
	in = g.graphInput(append(turns, graphSource{AnswerID: "next", Answer: "Now fixed."}))
	req, current := in.resume("model", saved)
	if current || req.Previous == nil || len(req.Lines) != 2 || req.Lines[0].N != 2 || req.Lines[1].N != 3 {
		t.Fatalf("expected previous selection and new answer: %+v", req)
	}
	req.Commits = map[string]string{"abc": "Fix"}
	req.Previous.Quotes = map[string]int{"abc": 1}
	req.Lines = []graphLine{in.Lines[0], in.Lines[2]}
	picks, err := req.selections(`{"quotes":{},"findings":[2,3,99]}`)
	if err != nil || picks.Quotes["abc"] != 1 || len(picks.Findings) != 1 || picks.Findings[0] != 3 {
		t.Fatalf("lost quote or accepted unseen line: %+v, %v", picks, err)
	}
	in.Lines[0].Text = "Different request"
	if req, _ := in.resume("model", saved); req.Previous != nil {
		t.Fatal("reused a changed source")
	}
}

func TestGraphFindingCondition(t *testing.T) {
	var data chatGraph
	in := data.graphInput([]graphSource{{AnswerID: "a", Answer: "When offline:\n\n- Saved edits stay local.\n- Sync stops."}, {AnswerID: "b", Answer: "- Panels stay visible."}})
	data.applyPicks(in, graphPicks{Findings: []int{3, 4}})
	if len(data.Investigation) != 2 || data.Investigation[0].Text != "When offline: Sync stops." || data.Investigation[1].Text != "Panels stay visible." {
		t.Fatal(data.Investigation)
	}
}

func TestGraphLandingQuote(t *testing.T) {
	rows := []graphDrawn{{OID: "landing", Subject: "Pause hidden terminals", Main: true, Carries: []string{"work"}}, {OID: "work", Subject: "Pause hidden terminals"}}
	data := chatGraph{Graphs: []graphDrawing{{Commits: rows}}}
	in := data.graphInput([]graphSource{{ID: "a", Text: "delay tool cards"}, {ID: "b", Text: "stop painting hidden tabs"}})
	for i := 1; i <= 2; i++ {
		data.applyPicks(in, graphPicks{Quotes: map[string]int{"landing": i, "work": i}})
		if (rows[0].Quote != nil) != (i == 2) || rows[1].Quote != nil {
			t.Fatalf("quote %d: %+v", i, rows[0].Quote)
		}
	}
}
