package browse

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func navigateDocumentBrowser(t *testing.T) *BrowseTools {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping browser integration in short mode")
	}
	tools := NewBrowseTools(t.Context(), 0)
	t.Cleanup(tools.Close)
	if _, err := tools.GetBrowserContext(); err != nil {
		if browserUnavailable(err.Error()) {
			t.Skipf("browser unavailable: %v", err)
		}
		t.Fatal(err)
	}
	return tools
}

func TestNavigateDocumentReplacement(t *testing.T) {
	tools := navigateDocumentBrowser(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<body>Test document</body>`)
	}))
	defer server.Close()

	var pinned navigationDocument
	err := tools.browserRun(t.Context(), "", "",
		chromedp.ActionFunc(func(ctx context.Context) error {
			var err error
			pinned, err = navigateDocument(ctx, server.URL)
			return err
		}),
		chromedp.WaitReady("body"),
		chromedp.Navigate(server.URL+"/replacement"),
		chromedp.WaitReady("body"),
	)
	if err != nil {
		t.Fatal(err)
	}

	var result any
	err = tools.browserRun(t.Context(), "", "", chromedp.ActionFunc(func(ctx context.Context) error {
		return pinned.evaluate(ctx, evalInput{Expression: `window.replacementTouched = true`}, &result)
	}))
	if err == nil || !strings.Contains(err.Error(), "navigation document changed") {
		t.Fatalf("evaluation did not reject replacement: result=%v err=%v", result, err)
	}
	out := tools.evalRun(t.Context(), evalInput{Expression: `typeof window.replacementTouched === "undefined"`})
	if out.Error != nil || out.LLMContent[0].Text != "<javascript_result>true</javascript_result>" {
		t.Fatalf("replacement document was touched: %+v", out)
	}
}

func TestNavigateDocumentMainWorld(t *testing.T) {
	tools := navigateDocumentBrowser(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<script>let documentMarker = "top"</script><iframe srcdoc="<script>let documentMarker = 'child'</script>"></iframe>`)
	}))
	defer server.Close()

	out := tools.navigateRun(t.Context(), navigateInput{
		URL: server.URL + "/", Expression: `let declared = documentMarker; Promise.resolve(declared)`,
	})
	if out.Error != nil || out.LLMContent[0].Text != `<javascript_result>"top"</javascript_result>` {
		t.Fatalf("expression did not run in the main world: %+v", out)
	}

	await := false
	out = tools.navigateRun(t.Context(), navigateInput{
		URL: server.URL + "/#fragment", Expression: `({declared, hash: location.hash, promise: new Promise(() => {})})`, Await: &await,
	})
	if out.Error != nil || out.LLMContent[0].Text != `<javascript_result>{"declared":"top","hash":"#fragment","promise":{}}</javascript_result>` {
		t.Fatalf("fragment navigation did not retain the main world: %+v", out)
	}
}

func TestNavigateDocumentLoadFailure(t *testing.T) {
	tools := navigateDocumentBrowser(t)
	if out := tools.networkEnableRun(); out.Error != nil {
		t.Fatal(out.Error)
	}
	parsed, truncate := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/truncated", http.StatusFound)
		case "/truncated":
			w.Header().Set("Content-Length", "32768")
			fmt.Fprint(w, `<body>Partial document<script>fetch('/parsed')</script>`, strings.Repeat("x", 16384))
			w.(http.Flusher).Flush()
			// Let the test disable logging after commit and before the transport failure.
			select {
			case <-truncate:
			case <-r.Context().Done():
			}
		case "/parsed":
			close(parsed)
		case "/healthy":
			fmt.Fprint(w, `<body>Complete document<iframe src="/truncated-frame"></iframe><img src="/broken-image">`)
		case "/truncated-frame", "/broken-image":
			w.Header().Set("Content-Length", "1000")
			fmt.Fprint(w, `Partial subresource`)
		}
	}))
	defer func() {
		server.CloseClientConnections()
		server.Close()
	}()

	finished := make(chan error, 1)
	go func() {
		finished <- tools.navigateRun(t.Context(), navigateInput{
			URL: server.URL + "/redirect", Expression: `window.inspectionRan = true`, Timeout: "5s",
		}).Error
	}()
	select {
	case <-parsed:
	case err := <-finished:
		t.Fatalf("navigation returned before the document committed: %v", err)
	}
	if out := tools.networkDisableRun(); out.Error != nil {
		t.Fatal(out.Error)
	}
	before := tools.networkRequestsSnapshot("")
	if !slices.ContainsFunc(before, func(req NetworkRequest) bool { return req.URL == server.URL+"/truncated" }) {
		t.Fatalf("did not record the document request while logging was enabled: %+v", before)
	}
	close(truncate)
	if err := <-finished; err == nil || !strings.Contains(err.Error(), "page load error net::ERR_CONTENT_LENGTH_MISMATCH") {
		t.Fatalf("expected the main document's network error, got %v", err)
	}
	out := tools.evalRun(t.Context(), evalInput{Expression: `window.inspectionRan === undefined`})
	if out.Error != nil || out.LLMContent[0].Text != "<javascript_result>true</javascript_result>" {
		t.Fatalf("expression ran on the truncated document: %+v", out)
	}

	out = tools.navigateRun(t.Context(), navigateInput{URL: server.URL + "/healthy", Expression: "location.pathname"})
	if out.Error != nil || out.LLMContent[0].Text != `<javascript_result>"/healthy"</javascript_result>` {
		t.Fatalf("subresource failure blocked a healthy document: %+v", out)
	}
	if after := tools.networkRequestsSnapshot(""); !slices.Equal(after, before) {
		t.Fatalf("network log changed after disabling recording: before=%+v after=%+v", before, after)
	}
}

func TestNavigateDocumentDownloadOnError(t *testing.T) {
	tools := navigateDocumentBrowser(t)
	const filename = "navigate-document-test.txt"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download":
			w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
			fmt.Fprint(w, "download")
		case "/wait":
			stop := context.AfterFunc(r.Context(), func() {
				tools.downloadsMutex.Lock()
				defer tools.downloadsMutex.Unlock()
				tools.downloadCond.Broadcast()
			})
			defer stop()
			tools.downloadsMutex.Lock()
			defer tools.downloadsMutex.Unlock()
			for r.Context().Err() == nil {
				for _, download := range tools.downloads {
					if download.SuggestedFilename == filename && download.Completed {
						if download.Error != "" {
							http.Error(w, download.Error, http.StatusInternalServerError)
						} else {
							t.Cleanup(func() { os.Remove(download.FinalPath) })
							fmt.Fprint(w, download.FinalPath)
						}
						return
					}
				}
				tools.downloadCond.Wait()
			}
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<a id="download" href="/download">Download</a>`)
		}
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})

	out := tools.navigateRun(t.Context(), navigateInput{URL: server.URL, Expression: `
		document.querySelector('#download').click();
		fetch('/wait').then(async response => {
			if (!response.ok) throw new Error("download failed");
			throw new Error('inspection sentinel');
		})`})
	if out.Error == nil {
		t.Fatalf("expected expression error: %+v", out)
	}
	for _, want := range []string{"page loaded; expression failed", "inspection sentinel", "Downloads completed:", "saved to: " + DownloadDir + "/navigate-document-test_"} {
		if !strings.Contains(out.Error.Error(), want) {
			t.Fatalf("missing %q from error: %v", want, out.Error)
		}
	}
}
