package exeenv

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func metadataResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestCurrentOutsideExeVMDoesNotProbeMetadata(t *testing.T) {
	r := &resolver{client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected metadata request outside exe.dev: %s", req.URL)
		return nil, nil
	})}}
	env, err := currentOnVM(filepath.Join(t.TempDir(), "missing-exe-dev-marker"), r)
	if err != nil {
		t.Fatal(err)
	}
	if got := env.ReflectionURL(); got != "https://reflection.int.exe.xyz" {
		t.Errorf("ReflectionURL() = %q, want prod", got)
	}
}

func TestCurrentInsideExeVMProbesMetadata(t *testing.T) {
	calls := 0
	r := &resolver{client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return metadataResponse(`{"reflection_url":"http://reflection.int.exe.cloud"}`), nil
	})}}
	env, err := currentOnVM(t.TempDir(), r)
	if err != nil {
		t.Fatal(err)
	}
	if got := env.ReflectionURL(); got != "http://reflection.int.exe.cloud" {
		t.Errorf("ReflectionURL() = %q, want local", got)
	}
	if calls != 1 {
		t.Errorf("metadata requests = %d, want 1", calls)
	}
}

func TestMetadataEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name string
		url  string
		want string
	}{
		{"production", "https://reflection.int.exe.xyz", "https://llm.team.exe.xyz"},
		{"local", "http://reflection.int.exe.cloud", "http://llm.team.exe.cloud"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			r := resolver{client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.String() != "http://169.254.169.254/" {
					t.Fatalf("metadata request URL = %q", req.URL)
				}
				return metadataResponse(`{"name":"my-box","source_ip":"10.42.0.42","reflection_url":"` + tc.url + `"}`), nil
			})}}
			for range 2 {
				env, err := r.current()
				if err != nil {
					t.Fatal(err)
				}
				if got := env.ReflectionURL(); got != tc.url {
					t.Errorf("ReflectionURL() = %q, want %q", got, tc.url)
				}
				if got := env.IntegrationURL("llm", true); got != tc.want {
					t.Errorf("IntegrationURL(llm, true) = %q, want %q", got, tc.want)
				}
				if got := env.VMName(); got != "my-box" {
					t.Errorf("VMName() = %q, want my-box", got)
				}
			}
			if calls != 1 {
				t.Errorf("metadata requests = %d, want one cached success", calls)
			}
		})
	}
}

func TestMetadataFallbackStaysProd(t *testing.T) {
	calls := 0
	r := resolver{
		client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("metadata unavailable")
			}
			return metadataResponse(`{"reflection_url":"http://reflection.int.exe.cloud"}`), nil
		})},
	}
	for range 3 {
		env, err := r.current()
		if err != nil {
			t.Fatal(err)
		}
		if got := env.ReflectionURL(); got != "https://reflection.int.exe.xyz" {
			t.Errorf("fallback ReflectionURL() = %q", got)
		}
	}
	if calls != 1 {
		t.Errorf("metadata requests = %d, want a single attempt", calls)
	}
}

func TestMetadataMissingFieldFallsBackToProd(t *testing.T) {
	r := resolver{client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return metadataResponse(`{"name":"old-box","source_ip":"10.42.0.42"}`), nil
	})}}
	env, err := r.current()
	if err != nil {
		t.Fatal(err)
	}
	if got := env.ReflectionURL(); got != "https://reflection.int.exe.xyz" {
		t.Errorf("fallback ReflectionURL() = %q", got)
	}
}

func TestMetadataUnavailableStatusFallsBackToProd(t *testing.T) {
	r := resolver{client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("not ready"))}, nil
	})}}
	env, err := r.current()
	if err != nil {
		t.Fatal(err)
	}
	if got := env.ReflectionURL(); got != "https://reflection.int.exe.xyz" {
		t.Errorf("fallback ReflectionURL() = %q", got)
	}
}

func TestMetadataMalformedURLDoesNotSilentlyFallBack(t *testing.T) {
	for _, badURL := range []string{"ftp://reflection.int.exe.xyz", "https://other.example", "https://reflection.int.exe.xyz/path", "https://reflection.int.exe.xyz:443"} {
		t.Run(badURL, func(t *testing.T) {
			r := resolver{client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return metadataResponse(`{"reflection_url":"` + badURL + `"}`), nil
			})}}
			if _, err := r.current(); err == nil {
				t.Fatalf("accepted invalid reflection_url %q", badURL)
			}
		})
	}
}

func TestMalformedMetadataDoesNotSilentlyFallBack(t *testing.T) {
	r := resolver{client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return metadataResponse(`{"reflection_url":`), nil
	})}}
	if _, err := r.current(); err == nil {
		t.Fatal("malformed metadata should return an error")
	}
}

func TestNewBuildsConfiguredEnvironment(t *testing.T) {
	env, err := New("https", "example.test")
	if err != nil {
		t.Fatal(err)
	}
	if got := env.ReflectionURL(); got != "https://reflection.int.example.test" {
		t.Fatalf("ReflectionURL() = %q", got)
	}
	if got := env.IntegrationURL("llm", true); got != "https://llm.team.example.test" {
		t.Fatalf("IntegrationURL() = %q", got)
	}
}

func TestNewRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name    string
		scheme  string
		boxHost string
		wantErr string
	}{
		{name: "missing scheme", boxHost: "example.test", wantErr: "scheme"},
		{name: "unsupported scheme", scheme: "ftp", boxHost: "example.test", wantErr: "scheme"},
		{name: "missing box host", scheme: "https", wantErr: "box_host"},
		{name: "URL as box host", scheme: "https", boxHost: "https://example.test", wantErr: "box_host"},
		{name: "path in box host", scheme: "https", boxHost: "example.test/path", wantErr: "box_host"},
		{name: "port in box host", scheme: "https", boxHost: "example.test:443", wantErr: "box_host"},
		{name: "space in box host", scheme: "https", boxHost: "example test", wantErr: "box_host"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.scheme, tt.boxHost)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("New(%q, %q) error = %v, want error containing %q", tt.scheme, tt.boxHost, err, tt.wantErr)
			}
		})
	}
}

func TestCurrentPrefersConfiguredEnvironment(t *testing.T) {
	old := configured.Load()
	t.Cleanup(func() { configured.Store(old) })

	env, err := New("https", "example.test")
	if err != nil {
		t.Fatal(err)
	}
	Configure(env)

	got, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	if got.ReflectionURL() != env.ReflectionURL() {
		t.Fatalf("Current().ReflectionURL() = %q, want %q", got.ReflectionURL(), env.ReflectionURL())
	}
}

func TestWebURLIsProductionOnly(t *testing.T) {
	prod, err := New("https", "exe.xyz")
	if err != nil {
		t.Fatal(err)
	}
	other, err := New("https", "example.test")
	if err != nil {
		t.Fatal(err)
	}
	if !prod.Production() || prod.WebURL() != "https://exe.dev" || prod.VMHost("box") != "box.exe.xyz" {
		t.Fatalf("production: %v %q %q", prod.Production(), prod.WebURL(), prod.VMHost("box"))
	}
	if other.Production() || other.WebURL() != "" || (Environment{}).Production() {
		t.Fatalf("other: %v %q", other.Production(), other.WebURL())
	}
	if got := other.ShelleyHost("box"); got != "box.shelley.example.test" {
		t.Fatalf("ShelleyHost = %q", got)
	}
}

// A machine that is not an exe.dev VM, such as one registered with exe.dev,
// has no /exe.dev and no metadata service. Whoever starts Shelley there
// names the environment in EXE_DEV_BOX_HOST.
func TestBoxHostVariableNamesTheEnvironment(t *testing.T) {
	old := configured.Load()
	configured.Store(nil)
	t.Cleanup(func() { configured.Store(old) })
	missing := filepath.Join(t.TempDir(), "missing-exe-dev-marker")

	t.Setenv(BoxHostEnv, "")
	if onExeDev(missing) {
		t.Error("with no marker and no variable, Shelley took itself to be on exe.dev")
	}

	t.Setenv(BoxHostEnv, "exe-staging.xyz")
	if !onExeDev(missing) {
		t.Error("with the variable set, Shelley did not take itself to be on exe.dev")
	}
	env, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := env.ReflectionURL(), "https://reflection.int.exe-staging.xyz"; got != want {
		t.Errorf("ReflectionURL() = %q, want %q", got, want)
	}

	t.Setenv(BoxHostEnv, "not a host")
	if _, err := Current(); err == nil {
		t.Error("a box host that is no hostname was taken")
	}
}

// Where the metadata service is not at the address a VM has it, as on a
// registered machine, whoever starts Shelley names the address.
func TestMetadataAddrVariableNamesTheAddress(t *testing.T) {
	t.Setenv(MetadataAddrEnv, "169.254.42.2")
	var asked string
	r := &resolver{client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		asked = req.URL.String()
		return metadataResponse(`{"name":"laptop"}`), nil
	})}}
	if got, err := r.name(); err != nil || got != "laptop" {
		t.Errorf("name() = %q, %v; want laptop", got, err)
	}
	if want := "http://169.254.42.2/"; asked != want {
		t.Errorf("asked %q, want %q", asked, want)
	}
}

// The name is asked for each time, so a rename shows in the next answer.
func TestNameIsAskedEachTime(t *testing.T) {
	names := []string{"laptop", "desk"}
	r := &resolver{client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != metadataURL() {
			t.Fatalf("metadata request URL = %q", req.URL)
		}
		name := names[0]
		names = names[1:]
		return metadataResponse(`{"name":"` + name + `"}`), nil
	})}}
	for _, want := range []string{"laptop", "desk"} {
		if got, err := r.name(); err != nil || got != want {
			t.Errorf("name() = %q, %v; want %q", got, err, want)
		}
	}
}

func TestPublicHostname(t *testing.T) {
	staging, err := New("https", "exe-staging.xyz")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		env                  Environment
		name, hostname, want string
	}{
		// A registered machine's own hostname is not its exe.dev name.
		{staging, "laptop", "Joshs-MacBook-Pro.local", "laptop.exe-staging.xyz"},
		// With no name known, a VM's hostname is taken to be its name.
		{Environment{}, "", "blue-fox", "blue-fox.exe.xyz"},
		{Environment{}, "", "blue-fox.example.com", "blue-fox.example.com"},
	} {
		if got := tc.env.PublicHostname(tc.name, tc.hostname); got != tc.want {
			t.Errorf("PublicHostname(%q, %q) = %q, want %q", tc.name, tc.hostname, got, tc.want)
		}
	}
}
