package lazycue

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
)

// storeJS stores who in each kind of storage a page of an origin has and
// registers a service worker.
const storeJS = `(async who => {
	document.cookie = 'who=' + who + '; path=/';
	localStorage.setItem('who', who);
	await new Promise((resolve, reject) => {
		const r = indexedDB.open('db');
		r.onupgradeneeded = () => r.result.createObjectStore('s');
		r.onerror = reject;
		r.onsuccess = () => {
			const tx = r.result.transaction('s', 'readwrite');
			tx.objectStore('s').put(who, 'who');
			tx.oncomplete = () => { r.result.close(); resolve(); };
			tx.onerror = reject;
		};
	});
	await navigator.serviceWorker.register('/sw.js');
	await navigator.serviceWorker.ready;
	return 'stored';
})`

// seenJS reports what of storeJS's a page of the origin sees: the cookie,
// localStorage, IndexedDB, the number of service workers and what the server
// got as a cookie.
const seenJS = `(async () => {
	const idb = await new Promise((resolve, reject) => {
		const r = indexedDB.open('db');
		r.onupgradeneeded = () => r.result.createObjectStore('s');
		r.onerror = reject;
		r.onsuccess = () => {
			const g = r.result.transaction('s').objectStore('s').get('who');
			g.onsuccess = () => { r.result.close(); resolve(g.result ?? 'none'); };
			g.onerror = reject;
		};
	});
	const workers = (await navigator.serviceWorker.getRegistrations()).length;
	const sent = await (await fetch('/cookie', {cache: 'no-store'})).text();
	return [document.cookie || 'none', localStorage.getItem('who') ?? 'none', idb, workers, sent || 'none'].join(' ');
})()`

// Browsers open at once share a Chrome but none of their pages' storage:
// cookies, localStorage, IndexedDB and service workers, of the same origin.
// Closing one leaves the others working, and a browser opened later starts
// out empty.
func TestBrowsersAreIsolated(t *testing.T) {
	t.Parallel()
	if os.Getenv("LAZYCUE_INTEGRATION") == "" {
		t.Skip("set LAZYCUE_INTEGRATION=1 to run LazyCue browser tests")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><title>isolated</title>`))
	})
	mux.HandleFunc("/sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte(`self.addEventListener('fetch', () => {})`))
	})
	mux.HandleFunc("/cookie", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("Cookie")))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	env := &Env{BaseURL: ts.URL}

	// in opens a browser in the Chrome of another, which may be full: the
	// browsers isolated from each other must share a Chrome to show anything.
	open := func(in *Browser) *Browser {
		t.Helper()
		var br *Browser
		var err error
		if in == nil {
			br, err = NewBrowser(context.Background(), Launch{})
		} else {
			chromesMu.Lock()
			in.chrome.browsers++
			chromesMu.Unlock()
			br, err = openBrowser(context.Background(), in.chrome, Launch{})
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(br.Close)
		runSteps(t, br, env, Step{Action: ActionNavigate, URL: "/"})
		return br
	}
	store := func(br *Browser, who string) {
		t.Helper()
		runSteps(t, br, env, Step{Action: ActionEval, Expression: storeJS + "('" + who + "')", Expect: ptr("stored")})
	}
	sees := func(br *Browser, want string) {
		t.Helper()
		runSteps(t, br, env, Step{Action: ActionEval, Expression: seenJS, Expect: ptr(want), Timeout: "1s"})
	}

	a := open(nil)
	b := open(a)
	if a.browserContext == b.browserContext {
		t.Fatal("two browsers share a browser context")
	}
	sees(a, "none none none 0 none")
	sees(b, "none none none 0 none")
	store(a, "a")
	sees(a, "who=a a a 1 who=a")
	sees(b, "none none none 0 none")
	store(b, "b")
	sees(a, "who=a a a 1 who=a")
	sees(b, "who=b b b 1 who=b")
	// Another tab of a browser shares its storage, as a user's does.
	runSteps(t, a, env, Step{Action: ActionNavigate, URL: "/", Tab: "A2"},
		Step{Action: ActionEval, Expression: seenJS, Expect: ptr("who=a a a 1 who=a"), Tab: "A2"})

	a.Close()
	sees(b, "who=b b b 1 who=b")
	runSteps(t, b, env, Step{Action: ActionNavigate, URL: "/", Tab: "B2"},
		Step{Action: ActionEval, Expression: seenJS, Expect: ptr("who=b b b 1 who=b"), Tab: "B2"})
	sees(open(b), "none none none 0 none")
}

// A Chrome that dies takes its browsers with it, but not those opened after:
// they get another Chrome. Not parallel: it crashes a Chrome the package's
// other tests may be using.
func TestBrowserOutlivesDeadChrome(t *testing.T) {
	if os.Getenv("LAZYCUE_INTEGRATION") == "" {
		t.Skip("set LAZYCUE_INTEGRATION=1 to run LazyCue browser tests")
	}
	a, err := NewBrowser(context.Background(), Launch{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	// The browser crashes before it answers.
	_ = cdpbrowser.Crash().Do(cdp.WithExecutor(context.Background(), session{a.control, ""}))
	<-a.control.lost
	b, err := NewBrowser(context.Background(), Launch{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	if b.control == a.control {
		t.Fatal("the new browser is in the dead Chrome")
	}
	env := &Env{BaseURL: serveHTML(t, `<!doctype html><title>alive</title>`)}
	runSteps(t, b, env, Step{Action: ActionNavigate, URL: "/"}, Step{Action: ActionAssertTitle, Text: "alive"})
	a.Close()
}

// Browsers opened at once fill a Chrome up to browsersPerChrome, then get
// others. Not parallel, so that the other tests' browsers take no room.
func TestBrowsersSpreadOverChromes(t *testing.T) {
	if os.Getenv("LAZYCUE_INTEGRATION") == "" {
		t.Skip("set LAZYCUE_INTEGRATION=1 to run LazyCue browser tests")
	}
	brs := make([]*Browser, 2*browsersPerChrome+1)
	var wg sync.WaitGroup
	for i := range brs {
		wg.Go(func() {
			br, err := NewBrowser(context.Background(), Launch{})
			if err != nil {
				t.Error(err)
				return
			}
			t.Cleanup(br.Close)
			brs[i] = br
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	in := map[*control]int{}
	for _, br := range brs {
		in[br.control]++
	}
	for _, n := range in {
		if n > browsersPerChrome {
			t.Errorf("a Chrome holds %d browsers, want at most %d", n, browsersPerChrome)
		}
	}
	if len(in) < 3 {
		t.Errorf("%d browsers share %d Chromes, want 3 or more", len(brs), len(in))
	}
	env := &Env{BaseURL: serveHTML(t, `<!doctype html><title>spread</title>`)}
	for _, br := range brs {
		runSteps(t, br, env, Step{Action: ActionNavigate, URL: "/"}, Step{Action: ActionAssertTitle, Text: "spread"})
	}
}
