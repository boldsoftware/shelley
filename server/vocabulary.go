package server

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// vocabularyTemplate seeds vocabulary.txt the first time Shelley transcribes.
const vocabularyTemplate = `# Vocabulary for transcribing your recordings: names, jargon, and
# identifiers that speech-to-text should spell exactly as written here.
# One term per line; lines starting with # are ignored. A short list
# works best: Shelley sends the first 15 terms, these and then those it
# learned from your dictation (vocabulary.learned.txt).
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

// readVocabulary returns the terms in the vocabulary file at path and then,
// with learned, those in the learned vocabulary beside it, up to
// maxVocabularyTerms. When the file at path does not exist, it creates it
// from vocabularyTemplate. With an error, it returns the terms it could read.
func readVocabulary(path string, learned bool) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	users, err := readVocabularyFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		err = createFile(path, vocabularyTemplate)
	}
	if learned {
		learnedTerms, learnedErr := readVocabularyFile(learnedVocabularyPath(path))
		if errors.Is(learnedErr, fs.ErrNotExist) {
			learnedErr = nil
		}
		users, err = mergeVocabulary(users, learnedTerms), errors.Join(err, learnedErr)
	}
	return users[:min(len(users), maxVocabularyTerms)], err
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

// mergeVocabulary returns first and then the terms in rest that are not
// already in it or earlier in rest, ignoring case.
func mergeVocabulary(first, rest []string) []string {
	merged := slices.Clone(first)
	for _, term := range rest {
		if !slices.ContainsFunc(merged, func(t string) bool { return strings.EqualFold(t, term) }) {
			merged = append(merged, term)
		}
	}
	return merged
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

// learnedVocabularyPath locates the learned vocabulary beside the user's
// vocabulary file at path. Shelley maintains it; the user's file is theirs.
func learnedVocabularyPath(path string) string {
	return filepath.Join(filepath.Dir(path), "vocabulary.learned.txt")
}

const learnedVocabularyHeader = "# Terms Shelley learned from dictation, most recent first. It rewrites this file; add your own to vocabulary.txt.\n"

// learnedVocabularyMu serializes learnVocabulary's read-modify-write.
var learnedVocabularyMu sync.Mutex

// learnVocabulary puts terms first in the learned vocabulary beside the
// vocabulary file at path, unless the user's file has them, keeping the
// maxVocabularyTerms most recently learned.
func learnVocabulary(path string, terms []string) error {
	if path == "" {
		return nil
	}
	learnedVocabularyMu.Lock()
	defer learnedVocabularyMu.Unlock()
	users, err := readVocabularyFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	learnedPath := learnedVocabularyPath(path)
	learned, err := readVocabularyFile(learnedPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	learned = mergeVocabulary(users, slices.Concat(terms, learned))[len(users):]
	learned = learned[:min(len(learned), maxVocabularyTerms)]
	if err := os.MkdirAll(filepath.Dir(learnedPath), 0o700); err != nil {
		return err
	}
	return os.WriteFile(learnedPath, []byte(learnedVocabularyHeader+strings.Join(learned, "\n")+"\n"), 0o600)
}

// createFile creates the file at path with contents unless it exists.
func createFile(path, contents string) error {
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
	_, err = file.WriteString(contents)
	return errors.Join(err, file.Close())
}
