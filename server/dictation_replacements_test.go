package server

import (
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
		if got := replaceDictation(tt.text, replacements); got != tt.want {
			t.Errorf("replaceDictation(%q) = %q, want %q", tt.text, got, tt.want)
		}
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
