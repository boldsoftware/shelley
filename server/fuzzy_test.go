package server

import (
	"slices"
	"strings"
	"testing"
)

func highlightedRunes(path string, idx []int) string {
	runes := []rune(path)
	var b strings.Builder
	for _, i := range idx {
		if i >= 0 && i < len(runes) {
			b.WriteRune(runes[i])
		}
	}
	return b.String()
}

func TestFuzzyMatchRanking(t *testing.T) {
	t.Parallel()

	t.Run("contiguous_filename_outranks_greedy_subsequence_trap", func(t *testing.T) {
		paths := []string{
			"resources/utils/list.go",
			"resources/utils/types.go",
			"projects/parser/result/",
			"projects/parser/result/result.go",
		}
		got := findFuzzyMulti("result", paths)
		if len(got) != 4 {
			t.Fatalf("expected 4 matches, got %+v", got)
		}
		topTwo := []string{got[0].str, got[1].str}
		if !slices.Contains(topTwo, "projects/parser/result/") || !slices.Contains(topTwo, "projects/parser/result/result.go") {
			t.Fatalf("expected result dir and result.go in top 2, got %+v", got)
		}
		for _, m := range got {
			if m.str == "projects/parser/result/result.go" {
				// Highlights must land on the basename "result", not scattered in "projects".
				wantIdx := []int{23, 24, 25, 26, 27, 28}
				if !slices.Equal(m.matchedIndexes, wantIdx) {
					t.Errorf("result.go matchedIndexes = %v (%q), want %v", m.matchedIndexes, highlightedRunes(m.str, m.matchedIndexes), wantIdx)
				}
			}
		}
	})

	t.Run("basename_match_outranks_parent_directory_only_match", func(t *testing.T) {
		paths := []string{
			"projects/parser/result/notes.go",
			"projects/parser/result/format-result.go",
		}
		got := findFuzzyMulti("result", paths)
		if len(got) != 2 {
			t.Fatalf("expected 2 matches, got %+v", got)
		}
		if got[0].str != "projects/parser/result/format-result.go" {
			t.Fatalf("expected format-result.go first, got %+v", got)
		}
		// "format-result.go" starts at rune 23; "result" is at 30..35.
		wantIdx := []int{30, 31, 32, 33, 34, 35}
		if !slices.Equal(got[0].matchedIndexes, wantIdx) {
			t.Errorf("format-result.go matchedIndexes = %v, want %v", got[0].matchedIndexes, wantIdx)
		}
	})

	t.Run("later_contiguous_word_beats_earlier_letter_trap", func(t *testing.T) {
		paths := []string{
			"workflows/tracker/events.go",
			"services/web/background-worker-pool.go",
		}
		got := findFuzzyMulti("worker", paths)
		if len(got) != 2 {
			t.Fatalf("expected 2 matches, got %+v", got)
		}
		if got[0].str != "services/web/background-worker-pool.go" {
			t.Fatalf("expected background-worker-pool.go first, got %+v", got)
		}
	})

	t.Run("abbreviation_prefers_basename_over_scattered_paths", func(t *testing.T) {
		paths := []string{
			"resources/styles/layout.css",
			"projects/parser/result/",
			"projects/parser/result/result.go",
		}
		got := findFuzzyMulti("rslt", paths)
		if len(got) != 3 {
			t.Fatalf("expected 3 matches, got %+v", got)
		}
		topTwo := []string{got[0].str, got[1].str}
		if !slices.Contains(topTwo, "projects/parser/result/") || !slices.Contains(topTwo, "projects/parser/result/result.go") {
			t.Fatalf("expected result dir and result.go in top 2 for %q, got %+v", "rslt", got)
		}
	})

	t.Run("multi_term_keeps_contiguous_words_intact_across_slash", func(t *testing.T) {
		paths := []string{
			"projects/parser/result/",
			"projects/parser/result/result.go",
		}
		got := findFuzzyMulti("parser result", paths)
		if len(got) != 2 {
			t.Fatalf("expected 2 matches, got %+v", got)
		}
		for _, m := range got {
			if m.str == "projects/parser/result/" {
				// "parser" at 9..14 and "result" at 16..21; must not split "parser" across '/'.
				wantIdx := []int{9, 10, 11, 12, 13, 14, 16, 17, 18, 19, 20, 21}
				if !slices.Equal(m.matchedIndexes, wantIdx) {
					t.Errorf("projects/parser/result/ matchedIndexes = %v, want %v", m.matchedIndexes, wantIdx)
				}
			}
		}
	})

	t.Run("multi_term_prefers_separated_words_over_run_together", func(t *testing.T) {
		paths := []string{
			"a/vmstorages3.md",
			"exelet/docs/vm-storage-s3-backup-design.md",
		}
		got := findFuzzyMulti("vm storage s3", paths)
		if len(got) != 2 {
			t.Fatalf("expected 2 matches, got %+v", got)
		}
		if got[0].str != "exelet/docs/vm-storage-s3-backup-design.md" {
			t.Fatalf("expected well-separated path first, got %+v", got)
		}
	})

	t.Run("multibyte_unicode_reports_rune_offsets", func(t *testing.T) {
		got := findFuzzyMulti("café main", []string{"café/main.go"})
		if len(got) != 1 {
			t.Fatalf("expected 1 match, got %+v", got)
		}
		if s := highlightedRunes(got[0].str, got[0].matchedIndexes); s != "cafémain" {
			t.Errorf("highlighted runes = %q (idx=%v), want %q", s, got[0].matchedIndexes, "cafémain")
		}
	})

	t.Run("duplicates_and_repeated_terms_deduplicated", func(t *testing.T) {
		dup := []string{"a/vm-storage.md", "a/vm-storage.md"}
		for _, q := range []string{"vm-storage", "vm storage storage"} {
			got := findFuzzyMulti(q, dup)
			if len(got) != 1 {
				t.Fatalf("query %q: expected 1 deduped match, got %+v", q, got)
			}
		}
		once := findFuzzyMulti("vm storage", []string{"a/vm-storage.md"})
		twice := findFuzzyMulti("vm storage storage", dup)
		if once[0].score != twice[0].score || !slices.Equal(once[0].matchedIndexes, twice[0].matchedIndexes) {
			t.Errorf("dedup mismatch: once=%+v twice=%+v", once[0], twice[0])
		}
	})

	t.Run("mid_word_basename_literal_outranks_scattered_subsequence", func(t *testing.T) {
		paths := []string{
			"resources/utils/list.go",
			"projects/parser/myresult.go",
		}
		got := findFuzzyMulti("result", paths)
		if len(got) != 2 {
			t.Fatalf("expected 2 matches, got %+v", got)
		}
		if got[0].str != "projects/parser/myresult.go" {
			t.Fatalf("expected myresult.go first, got %+v", got)
		}
	})

	t.Run("single_char_and_empty_queries", func(t *testing.T) {
		if got := findFuzzyMulti("   ", []string{"a.go"}); len(got) != 0 {
			t.Fatalf("expected no matches for whitespace query, got %+v", got)
		}
		paths := []string{"dir/bar.go", "dir/a.go", "a/other.go"}
		got := findFuzzyMulti("a", paths)
		if len(got) != 3 {
			t.Fatalf("expected 3 matches, got %+v", got)
		}
		if got[0].str != "dir/a.go" {
			t.Fatalf("expected exact stem dir/a.go first, got %+v", got)
		}
		if !slices.Equal(got[0].matchedIndexes, []int{4}) {
			t.Errorf("dir/a.go matchedIndexes = %v, want [4]", got[0].matchedIndexes)
		}
	})
}
