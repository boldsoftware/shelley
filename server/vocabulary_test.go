package server

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReadVocabulary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vocabulary.txt")
	content := "# comment\n\n  exe.dev  \nShelley\n  # indented comment\nJosh  Bleecher Snyder\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readVocabulary(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"exe.dev", "Shelley", "Josh Bleecher Snyder"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("vocabulary = %q, want %q", got, want)
	}
}

func TestReadVocabularyCreatesTemplate(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".config", "shelley", "vocabulary.txt")
	got, err := readVocabulary(path, true)
	if err != nil || got != nil {
		t.Fatalf("readVocabulary = %q, %v; want nil, nil", got, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != vocabularyTemplate {
		t.Fatalf("created %q", data)
	}
	if got, err := readVocabulary(path, true); err != nil || got != nil {
		t.Fatalf("template yields %q, %v; want nil, nil", got, err)
	}
}

// Terms the transcription API would reject are left out, and only the first
// maxVocabularyTerms are kept.
func TestReadVocabularyLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vocabulary.txt")
	content := "a<b\nc>d\n"
	for i := range maxVocabularyTerms + 1 {
		content += fmt.Sprintf("term%d\n", i)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readVocabulary(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxVocabularyTerms || got[0] != "term0" || got[len(got)-1] != fmt.Sprintf("term%d", maxVocabularyTerms-1) {
		t.Fatalf("vocabulary = %q", got)
	}
}

func TestReadVocabularyNoPath(t *testing.T) {
	if got, err := readVocabulary("", true); err != nil || got != nil {
		t.Fatalf("readVocabulary(\"\", true) = %q, %v", got, err)
	}
}
