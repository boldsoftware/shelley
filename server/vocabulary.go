package server

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// vocabularyTemplate seeds vocabulary.txt the first time Shelley transcribes.
const vocabularyTemplate = `# Vocabulary for transcribing your recordings: names, jargon, and
# identifiers that speech-to-text should spell exactly as written here.
# One term per line; lines starting with # are ignored. A short list
# works best: Shelley sends the first 15 terms.
`

// maxVocabularyTerms bounds the keywords sent with a recording. The more
// there are, the less each one helps.
const maxVocabularyTerms = 15

// userVocabularyPath locates the user's vocabulary.txt; tests replace it.
var userVocabularyPath = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "shelley", "vocabulary.txt")
}

// readVocabulary returns the first maxVocabularyTerms terms in the vocabulary
// file at path. When the file does not exist, it creates it from
// vocabularyTemplate.
func readVocabulary(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	terms, err := readVocabularyFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, createVocabulary(path)
	}
	return terms[:min(len(terms), maxVocabularyTerms)], err
}

// readVocabularyFile returns the terms in the file at path, in order.
func readVocabularyFile(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var terms []string
	for line := range strings.Lines(string(data)) {
		if term := vocabularyTerm(line); validVocabularyTerm(term) {
			terms = append(terms, term)
		}
	}
	return terms, nil
}

// vocabularyTerm returns line without surrounding or repeated whitespace.
func vocabularyTerm(line string) string {
	return strings.Join(strings.Fields(line), " ")
}

// validVocabularyTerm reports whether term can be a keyword: not empty, not
// a comment, and without the angle brackets that the transcription API
// rejects.
func validVocabularyTerm(term string) bool {
	return term != "" && !strings.HasPrefix(term, "#") && !strings.ContainsAny(term, "<>")
}

func createVocabulary(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = file.WriteString(vocabularyTemplate)
	return errors.Join(err, file.Close())
}
