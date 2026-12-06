package server

import (
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestReplaceDictation(t *testing.T) {
	t.Parallel()
	var replacements []dictationReplacement
	for _, r := range [][2]string{
		{`\bkube ?cuddle\b`, "kubectl"},
		{`(?i)\bxe ops\b`, "exe-ops"},
		{`\bkubectl (\w+)d\b`, "${1}d with kubectl"},
		{`\$5`, "$$6"},
	} {
		replacements = append(replacements, dictationReplacement{regexp.MustCompile(r[0]), r[1]})
	}
	for _, tt := range []struct{ text, want string }{
		{"run kube cuddle's kubecuddle", "run kubectl's kubectl"},
		{"kube cuddles, akubecuddle and Kube cuddle stay", "kube cuddles, akubecuddle and Kube cuddle stay"},
		{"restart XE ops and Xe Ops", "restart exe-ops and exe-ops"},
		{"kubecuddle restarted", "restarted with kubectl"},
		{"costs $5", "costs $6"},
		{"", ""},
	} {
		if got, _ := replaceDictation(tt.text, replacements); got != tt.want {
			t.Errorf("replaceDictation(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
	// Only those that change the text count as replaced.
	if _, changed := replaceDictation("kubectl, kube cuddle", replacements); dictationRules(changed) != `\bkube ?cuddle\b -> kubectl` {
		t.Errorf("changed = %q", dictationRules(changed))
	}
}

func TestReadDictationReplacements(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "shelley", "dictation-replacements.txt")
	got, err := readDictationReplacements(path)
	if err != nil || len(got) != 0 {
		t.Fatalf("readDictationReplacements() = %v, %v; want none", got, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != dictationReplacementsTemplate {
		t.Fatalf("created %q, %v; want the template", data, err)
	}
	if got, err := readDictationReplacements(path); err != nil || len(got) != 0 {
		t.Fatalf("template has replacements %v, %v", got, err)
	}

	data := "\uFEFF" + `\bkube cuddle\b -> kubectl` + "\r\n" + dictationReplacementsTemplate + `
x->y -> a -> b
` + `\bum\b,?  -> ` + "\n" + ` kube ->  k8s ` + `
\buh\b ->
no arrow
 -> nothing to match
\b(unclosed -> x
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = readDictationReplacements(path)
	var lines []string
	for _, r := range got {
		lines = append(lines, r.Pattern.String()+" -> "+r.Replacement)
	}
	if got, want := strings.Join(lines, "\n"), "\\bkube cuddle\\b -> kubectl\nx->y -> a -> b\n\\bum\\b,?  -> \n kube ->  k8s \n\\buh\\b -> "; got != want {
		t.Errorf("readDictationReplacements() = %q, want %q", got, want)
	}
	for _, line := range []string{":12:", ":13:", ":14: error parsing regexp"} {
		if err == nil || !strings.Contains(err.Error(), line) {
			t.Errorf("error %v does not report line %s", err, line)
		}
	}
}

// Each transcription logs which version of the replacements it used; the
// rules themselves are logged only when that version changes.
func TestTranscriptionReplacementsLogsVersion(t *testing.T) {
	t.Parallel()
	var logs lockedBuffer
	s := &Server{logger: slog.New(slog.NewTextHandler(&logs, nil)), vocabularyPath: filepath.Join(t.TempDir(), "vocabulary.txt")}
	path := dictationReplacementsPath(s.vocabularyPath)
	write := func(data string) {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("# none\n")
	if _, v := s.transcriptionReplacements(); v != "" {
		t.Errorf("version without rules = %q", v)
	}
	write("a -> b\n")
	_, v1 := s.transcriptionReplacements()
	_, again := s.transcriptionReplacements()
	write("# comment\na -> b\n")
	_, same := s.transcriptionReplacements()
	write("a -> c\n")
	_, v2 := s.transcriptionReplacements()
	if v1 == "" || v1 != again || v1 != same || v2 == v1 {
		t.Errorf("versions = %q, %q, %q, %q", v1, again, same, v2)
	}
	if got := strings.Count(logs.String(), `msg="Dictation replacements"`); got != 2 {
		t.Errorf("logged the rules %d times, want 2:\n%s", got, logs.String())
	}
	if !strings.Contains(logs.String(), "version="+v2+` rules="a -> c"`) {
		t.Errorf("logs lack version %s:\n%s", v2, logs.String())
	}
}
