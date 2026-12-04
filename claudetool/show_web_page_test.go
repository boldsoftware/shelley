package claudetool

import (
	"encoding/json"
	"testing"
)

func TestShowWebPage(t *testing.T) {
	var tool func(string) (string, any, error)
	for _, tl := range NewToolSet(t.Context(), ToolSetConfig{}).Tools() {
		if tl.Name == ShowWebPageName {
			tool = func(in string) (string, any, error) {
				out := tl.Run(t.Context(), json.RawMessage(in))
				if out.Error != nil {
					return "", out.Display, out.Error
				}
				return out.LLMContent[0].Text, out.Display, nil
			}
		}
	}
	if tool == nil {
		t.Fatal("show_web_page is not in the default tool set")
	}
	for _, u := range []string{"http://localhost:3000/foo?x=1#y", "https://example.com", "HTTP://127.0.0.1:8000/"} {
		text, display, err := tool(`{"url":` + mustMarshal(t, u) + `}`)
		if err != nil || text != "Shown to the user." || display != (ShowWebPageDisplay{URL: u}) {
			t.Fatalf("%s: %q %#v %v", u, text, display, err)
		}
	}
	for _, in := range []string{`{}`, `{"url":""}`, `{"url":"localhost:3000"}`, `{"url":"file:///etc/passwd"}`, `{"url":"javascript:alert(1)"}`, `{"url":"http:///path"}`, `{"url":" http://localhost:3000"}`, `{"url":3}`} {
		if _, display, err := tool(in); err == nil || display != nil {
			t.Fatalf("%s: want an error and no display, got %#v %v", in, display, err)
		}
	}
}

func mustMarshal(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
