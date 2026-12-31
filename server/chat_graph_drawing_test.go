package server

import (
	"slices"
	"strconv"
	"testing"
)

func TestDrawGraphSequentialLandings(t *testing.T) {
	nodes := map[string]*graphDrawn{"base": {OID: "base"}}
	tip := "base"
	want := []string{tip}
	for i := range 32 {
		work, land := "work"+strconv.Itoa(i), "land"+strconv.Itoa(i)
		nodes[work] = &graphDrawn{OID: work, Parent: tip}
		nodes[land] = &graphDrawn{OID: land, Parent: tip, Carries: []string{work}}
		want = append(want, work, land)
		tip = land
	}
	slices.Reverse(want)
	for i, c := range orderGraph(nodes) {
		if c.OID != want[i] {
			t.Fatalf("commit %d: got %s, want %s", i, c.OID, want[i])
		}
	}
}

func TestDrawGraph(t *testing.T) {
	a := graphAncestry{
		log: map[string]graphLogEntry{
			"land": {"", []string{"m2"}, "", 9}, "m2": {"", []string{"m1"}, "Other", 8}, "m1": {"", nil, "Base", 1},
			"work": {"", []string{"m1"}, "", 7}, "old": {"", []string{"m1"}, "", 6},
			"tip": {"", []string{"mid"}, "", 5}, "mid": {"", []string{"start"}, "Middle", 4}, "start": {"", []string{"m1"}, "", 3},
		},
		main: map[string]bool{"land": true, "m2": true, "m1": true},
	}
	got := drawGraph([]graphDrawn{
		{OID: "land", Subject: "Fix"},
		{OID: "work", Subject: "Fix", MatchOID: "land", Match: "equivalent"},
		{OID: "old", Subject: "Fix", MatchOID: "land", Match: "absorbed"},
		{OID: "tip", Subject: "Try"},
		{OID: "mid", Subject: "Middle"},
		{OID: "start", Subject: "Start"},
	}, a)
	var order []string
	byID := map[string]graphDrawn{}
	for _, c := range got {
		order = append(order, c.OID)
		byID[c.OID] = c
	}
	if want := []string{"land", "old", "work", "tip", "mid", "start", "m1"}; !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	land := byID["land"]
	if land.Parent != "m1" || land.Skipped != 1 || !slices.Equal(land.Carries, []string{"old", "work"}) {
		t.Errorf("land = %+v", land)
	}
	if !byID["work"].Same || !byID["m1"].Base || byID["tip"].Parent != "mid" {
		t.Errorf("work = %+v, base = %+v, tip = %+v", byID["work"], byID["m1"], byID["tip"])
	}
}

func TestDrawGraphDetail(t *testing.T) {
	if got := graphDetail("This is the change:\n\n- Keep the list open after a jump.\n- More fixes."); got != "Keep the list open after a jump." {
		t.Errorf("bullet = %q", got)
	}
	if got := graphDetail("Co-authored-by: Jane <example@example.com>"); got != "" {
		t.Errorf("trailer = %q", got)
	}
}

func TestDrawGraphReplayedDraft(t *testing.T) {
	patch := &graphPatch{distinctive: 2, lines: map[string]int{"+a": 1, "-b": 1}}
	a := graphAncestry{
		log: map[string]graphLogEntry{
			"land": {"", []string{"b"}, "", 0}, "local": {"", []string{"b"}, "", 0}, "draft": {"", []string{"b"}, "", 5},
			"old": {"", []string{"a"}, "", 1}, "other": {"", []string{"a"}, "", 1}, "b": {"", []string{"a"}, "", 0},
		},
		main:     map[string]bool{"land": true, "b": true, "a": true},
		rewrites: map[string]*graphRewrite{"local": {From: "draft"}},
		patches:  map[string]*graphPatch{"draft": patch, "old": patch, "other": {lines: map[string]int{"+a": 1}}},
	}
	got := drawGraph([]graphDrawn{
		{OID: "land"},
		{OID: "local", Branch: "topic", MatchOID: "land", Match: "equivalent"},
		{OID: "draft", Branch: "topic", MatchOID: "land", Match: "absorbed"},
		{OID: "old", Branch: "topic", MatchOID: "land", Match: "absorbed"},
		{OID: "other", Branch: "topic", MatchOID: "land", Match: "absorbed"},
	}, a)
	for _, c := range got {
		if c.SupersededBy != (map[string]string{"old": "draft"})[c.OID] {
			t.Errorf("unexpected replacement for %s: %s", c.OID, c.SupersededBy)
		}
	}
}

func TestGraphRelatedWork(t *testing.T) {
	dir, base := graphTestRepo(t)
	const text = "Keep the release window open for incoming updates."
	const code = "enableReleaseWindow(true)\nsubscribeToIncomingUpdates()\nnotifyReleaseWindowObservers()\n"
	draft := graphTestCommit(t, dir, code+"draft\n", "Keep the release window open")
	runGit(t, dir, "reset", "-q", "--hard", base)
	landed := graphTestCommit(t, dir, code+"final\n", "Review changes\n\nShow the notification area. "+text)
	runGit(t, dir, "reset", "-q", "--hard", base)
	other := graphTestCommit(t, dir, code+"another\n", "Review later\n\n"+text)
	patches, _, err := graphPatchesBounded(t.Context(), dir, draft, landed, other)
	if err != nil {
		t.Fatal(err)
	}
	rows := []graphDrawn{{OID: draft, Subject: "Keep the release window open"}, {OID: landed, Main: true, Carries: []string{"source"}}, {OID: other, Main: true, Carries: []string{"source"}}}
	check := func(n int, want string) {
		t.Helper()
		rows[0].Related = nil
		if err := addGraphSizes(t.Context(), dir, rows[:n], patches); err != nil {
			t.Fatal(err)
		}
		var got string
		if note := rows[0].Related; note != nil {
			got = note.ID + " " + note.Text
		}
		if got != want || rows[0].Match != "" {
			t.Fatalf("note = %q, want %q", got, want)
		}
	}
	check(2, landed+" "+text)
	check(3, "")
	delete(patches, draft)
	check(2, "")
}
