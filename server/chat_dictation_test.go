package server

import (
	"fmt"
	"slices"
	"testing"
)

func TestTranscriptionChatVocabulary(t *testing.T) {
	var saved []string
	for i := 1; i < maxVocabularyTerms; i++ {
		saved = append(saved, fmt.Sprintf("term%d", i))
	}
	for _, tc := range []struct {
		name  string
		saved []string
		chat  []string
		want  []string
	}{
		{"recent first", []string{"Shelley"}, []string{"`runsc` `skill.ts` `D6EFB248` `shelley`", "`discard` `LazyCUE`"}, []string{"Shelley", "skill.ts", "runsc", "LazyCUE"}},
		{"repetition across messages", nil, []string{"no inline names", "`twig` `onlyonce` `onlyonce`", "`twig`", "`TooOld`"}, []string{"twig"}},
		{"plain hex word", nil, []string{"`defaced` `d6efb248` `main` `git log` `/tmp/code.ts`"}, []string{"defaced"}},
		{"no fenced code", nil, []string{"~~~go\n`HiddenName`\n~~~\n``visible``"}, []string{"visible"}},
		{"credential prefixes", nil, []string{"`sk-abc123xyz` `ghp_someMixedCase`"}, nil},
		{"saved budget", saved, []string{"`one` `two`"}, append(slices.Clone(saved), "two")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := chatDictationKeywords(tc.saved, tc.chat); !slices.Equal(got, tc.want) {
				t.Fatalf("got %q; want %q", got, tc.want)
			}
		})
	}
}
