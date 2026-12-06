package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// dictationReplacementsTemplate seeds dictation-replacements.txt the first
// time Shelley transcribes.
const dictationReplacementsTemplate = `# Automated rewrites of transcribed recordings, one rule per line:
#   \bkube ?cuddle\b -> kubectl
# Patterns are Go regular expressions. In replacements, ${1} is the first
# group and $$ is a literal $. Rules are evaluated top to bottom, like sed.
# Lines starting with # are ignored.
`

// A dictationReplacement replaces the matches of Pattern in a transcript
// with Replacement, as in [regexp.Regexp.ReplaceAllString].
type dictationReplacement struct {
	Pattern     *regexp.Regexp
	Replacement string
}

// transcriptionReplacements returns the user's dictation replacements and
// their version, which changes only with the rules and is empty without
// any. It logs the rules when their version changes, so the log tells what
// each transcription had. An
// unreadable or malformed file is logged and ignored as far as it is: it must
// not cost the recording.
func (s *Server) transcriptionReplacements() ([]dictationReplacement, string) {
	if s.vocabularyPath == "" {
		return nil, ""
	}
	path := dictationReplacementsPath(s.vocabularyPath)
	replacements, err := readDictationReplacements(path)
	if err != nil {
		s.logger.Warn("Reading dictation replacements", "path", path, "error", err)
	}
	if len(replacements) == 0 {
		return nil, ""
	}
	rules := dictationRules(replacements)
	sum := sha256.Sum256([]byte(rules))
	version := hex.EncodeToString(sum[:6])
	if s.loggedReplacements.Swap(version) != version {
		s.logger.Info("Dictation replacements", "path", path, "version", version, "rules", rules)
	}
	return replacements, version
}

// dictationRules returns replacements as the lines of a file, without
// comments.
func dictationRules(replacements []dictationReplacement) string {
	lines := make([]string, len(replacements))
	for i, r := range replacements {
		lines[i] = r.Pattern.String() + " -> " + r.Replacement
	}
	return strings.Join(lines, "\n")
}

// dictationReplacementsPath locates dictation-replacements.txt beside the
// vocabulary file at vocabularyPath.
func dictationReplacementsPath(vocabularyPath string) string {
	return filepath.Join(filepath.Dir(vocabularyPath), "dictation-replacements.txt")
}

// readDictationReplacements returns the replacements in the file at path,
// creating it from dictationReplacementsTemplate when it does not exist.
// Each line is "pattern -> replacement", split at the first " -> ", with
// spaces kept on both sides; one ending in " ->" deletes what pattern
// matches. With an error, it returns the replacements it
// could read.
func readDictationReplacements(path string) ([]dictationReplacement, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, createFile(path, dictationReplacementsTemplate)
	}
	if err != nil {
		return nil, err
	}
	var replacements []dictationReplacement
	var errs []error
	for i, line := range strings.Split(strings.TrimPrefix(string(data), "\uFEFF"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if trimmed := strings.TrimSpace(line); trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		pattern, replacement, ok := strings.Cut(line, " -> ")
		if !ok {
			// Editors strip the space a deletion would end in.
			pattern, ok = strings.CutSuffix(line, " ->")
		}
		if !ok || pattern == "" {
			errs = append(errs, fmt.Errorf("%s:%d: want pattern -> replacement", path, i+1))
			continue
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s:%d: %w", path, i+1, err))
			continue
		}
		replacements = append(replacements, dictationReplacement{re, replacement})
	}
	return replacements, errors.Join(errs...)
}

// replaceDictation applies replacements to text in order, each to what the
// ones before it left. It also returns those that changed the text.
func replaceDictation(text string, replacements []dictationReplacement) (string, []dictationReplacement) {
	var changed []dictationReplacement
	for _, r := range replacements {
		if replaced := r.Pattern.ReplaceAllString(text, r.Replacement); replaced != text {
			text = replaced
			changed = append(changed, r)
		}
	}
	return text, changed
}
