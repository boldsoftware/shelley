package server

import "testing"

func TestPhraseSearchText(t *testing.T) {
	got := phraseSearchText(`See [this](:?"foo") and [that](#phrase-links-m-11111111-m-22222222?q=bar).`)
	if want := "See this and [that]."; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRewritePhraseLinks(t *testing.T) {
	history := []phraseSource{
		{frag: "11111111", text: "stage the rollout"},
		{frag: "22222222", text: "stage the rollout and check the snapshot"},
		{frag: "33333333", text: "check the database with SQLite."},
		{frag: "44444444", text: "SQLite can export a copy; sqlite can also import it."},
	}
	for _, tc := range []struct {
		name, input, want string
	}{
		{"unique", `[earlier](:?"the snapshot")`, `[earlier](/c/cDemo#m-22222222)`},
		{"multiple", `[earlier](:?"stage the rollout")`, `[earlier](#phrase-links-m-11111111-m-22222222?q=stage+the+rollout)`},
		{"case insensitive unique", `[earlier](:?"SQLITE.")`, `[earlier](/c/cDemo#m-33333333)`},
		{"exact case first", `[earlier](:?"sqlite")`, `[earlier](#phrase-links-m-44444444-m-33333333?q=sqlite)`},
		{"missing", `[earlier](:?"no such phrase")`, `earlier`},
		{"inline code", "`[earlier](:?\"the snapshot\")`", "`[earlier](:?\"the snapshot\")`"},
		{"fenced code", "```\n[earlier](:?\"the snapshot\")\n```", "```\n[earlier](:?\"the snapshot\")\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rewritePhraseLinks(tc.input, "cDemo", history); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
