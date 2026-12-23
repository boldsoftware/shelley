package modelsdev

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "refresh api.json from https://models.dev")

// snapshotProviders are the models.dev providers api.json keeps: those that
// exe.dev serves, that Shelley special-cases, or that people commonly connect
// directly. Upstream has
// hundreds more, mostly resellers of the same models. They are over 90% of
// the data and change constantly, which buries the changes that matter here.
var snapshotProviders = []string{
	"anthropic",
	"bailing",
	"chutes",
	"deepseek",
	"fireworks-ai",
	"google",
	"groq",
	"mistral",
	"moonshotai",
	"moonshotai-cn",
	"nvidia",
	"openai",
	"opencode",
	"opencode-go",
	"openrouter",
	"togetherai",
	"xai",
	"zai",
	"zai-coding-plan",
	"zhipuai",
	"zhipuai-coding-plan",
}

type (
	rawFields = map[string]json.RawMessage
	// snapshot is api.json: provider fields by provider ID.
	snapshot = map[string]rawFields
)

// TestSnapshot checks that api.json is as -update writes it.
func TestSnapshot(t *testing.T) {
	data := apiJSON
	if *update {
		data = fetchLive(t)
	}
	all, src := decode[snapshot](t, data), make(snapshot)
	for _, id := range snapshotProviders {
		if all[id] == nil {
			t.Fatalf("no provider %q", id)
		}
		src[id] = all[id]
	}

	out := formatSnapshot(t, src)
	if !reflect.DeepEqual(decode[map[string]providerEntry](t, encode(t, src)), decode[map[string]providerEntry](t, out)) {
		t.Fatal("formatting the snapshot lost data this package reads")
	}

	if *update {
		if err := os.WriteFile("api.json", out, 0o644); err != nil {
			t.Fatal(err)
		}
	} else if !bytes.Equal(apiJSON, out) {
		t.Fatal("api.json was not written by -update; see the package doc")
	}
}

// TestExtraModels checks that extra.json only fills gaps in api.json.
func TestExtraModels(t *testing.T) {
	providers := decode[map[string]providerEntry](t, apiJSON)
	for id, p := range decode[map[string]providerEntry](t, extraJSON) {
		for name := range p.Models {
			if _, ok := providers[id].Models[name]; ok {
				t.Errorf("api.json now has %s/%s; delete it from extra.json", id, name)
			}
		}
	}
}

func fetchLive(t *testing.T) []byte {
	t.Helper()
	resp, err := http.Get("https://models.dev/api.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("models.dev returned %s", resp.Status)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// formatSnapshot renders src sorted, one model field per line, with only the
// fields that providerEntry and modelEntry read.
func formatSnapshot(t *testing.T, src snapshot) []byte {
	t.Helper()
	providers := make(rawFields)
	for id, fields := range src {
		models := make(rawFields)
		for name, model := range decode[map[string]rawFields](t, fields["models"]) {
			models[name] = object(t, "   ", trim[modelEntry](t, model))
		}
		provider := trim[providerEntry](t, fields)
		provider["models"] = object(t, "  ", models)
		providers[id] = object(t, " ", provider)
	}
	return append(object(t, "", providers), '\n')
}

// object renders a JSON object with each field on its own line.
func object(t *testing.T, indent string, fields rawFields) []byte {
	t.Helper()
	var lines []string
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		lines = append(lines, indent+" "+string(encode(t, k))+": "+string(fields[k]))
	}
	return []byte("{\n" + strings.Join(lines, ",\n") + "\n" + indent + "}")
}

// trim returns the fields that have a json tag in T, compacted.
func trim[T any](t *testing.T, fields rawFields) rawFields {
	t.Helper()
	kept := make(rawFields)
	for _, f := range reflect.VisibleFields(reflect.TypeFor[T]()) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if v, ok := fields[name]; ok {
			kept[name] = encode(t, v)
		}
	}
	return kept
}
