package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"shelley.exe.dev/exeenv"
)

// A registered machine's own hostname is whatever its owner called it, so
// Shelley there names the box by what exe.dev calls it, which whoever
// started Shelley says where to ask for.
func TestPublicHostnameIsWhatExeDevCallsARegisteredMachine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"name":"laptop"}`)
	}))
	defer srv.Close()
	t.Setenv(exeenv.BoxHostEnv, "exe-staging.xyz")
	t.Setenv(exeenv.MetadataAddrEnv, strings.TrimPrefix(srv.URL, "http://"))

	// TestMain names the environment for every test in this package.
	env, err := exeenv.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := publicHostname(), env.VMHost("laptop"); got != want {
		t.Errorf("publicHostname() = %q, want %q", got, want)
	}
}
