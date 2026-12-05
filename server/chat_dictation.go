package server

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

var (
	inlineName       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{1,31}$`)
	hashName         = regexp.MustCompile(`^[[:xdigit:]]{7,64}$`)
	mixedName        = regexp.MustCompile(`[a-z][A-Z]`)
	plainName        = regexp.MustCompile(`^[a-z][a-z0-9-]{2,19}$`)
	credentialPrefix = regexp.MustCompile(`(?i)^(sk-|gh[pousr]_|github_pat_|xox[baprs]-|akia|asia[A-Z0-9]{16}$)`)
)

func dictationCodeNames(message string) []string {
	source := []byte(message)
	root := goldmark.DefaultParser().Parse(text.NewReader(source))
	var names []string
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && n.Kind() == ast.KindCodeSpan {
			if child, ok := n.FirstChild().(*ast.Text); ok && child.NextSibling() == nil {
				name := string(child.Segment.Value(source))
				if inlineName.MatchString(name) && !credentialPrefix.MatchString(name) && !(hashName.MatchString(name) && strings.ContainsAny(name, "0123456789")) {
					names = append(names, name)
				}
			}
		}
		return ast.WalkContinue, nil
	})
	slices.Reverse(names)
	return names
}

func chatDictationKeywords(saved, newestFirst []string) []string {
	var messages [][]string
	counts := map[string]int{}
	for _, msg := range newestFirst[:min(3, len(newestFirst))] {
		names := dictationCodeNames(msg)
		seen := map[string]bool{}
		for _, name := range names {
			if !seen[name] {
				counts[name]++
				seen[name] = true
			}
		}
		messages = append(messages, names)
	}
	result := slices.Clone(saved)
	for i, names := range messages {
		for _, name := range names {
			if len(result) >= min(maxVocabularyTerms, len(saved)+3) {
				return result
			}
			switch name {
			case "main", "true", "false", "null", "done", "source", "review", "steps":
				continue
			}
			switch filepath.Ext(name) {
			case ".vue", ".ts", ".go", ".js", ".css", ".py", ".cue", ".md", ".yaml", ".json":
			default:
				if !mixedName.MatchString(name) && !(plainName.MatchString(name) && (i == 0 || counts[name] > 1)) {
					continue
				}
			}
			result = mergeVocabulary(result, []string{name})
		}
	}
	return result
}
