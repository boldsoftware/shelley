package lazycue

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/chromedp/cdproto"
	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	jsonv2 "github.com/go-json-experiment/json"
)

// control is lazycue's own CDP connection to a shared browser, beside
// chromedp's. On it lazycue attaches to every page as Chrome creates it,
// paused before it runs, and sets the page up as the Launch of the Browser
// whose browser context it is in says, so that a page a tab opens (a popup)
// starts out like the tabs do, as with Playwright. Its session stays attached
// for the page's life: it holds the page's emulation and init scripts and
// answers its dialogs. chromedp cannot do this, as it drops the messages of
// sessions it did not attach itself.
type control struct {
	conn *chromedp.Conn

	wmu  sync.Mutex // serializes writes
	next atomic.Int64

	mu      sync.Mutex
	replies map[int64]chan *cdproto.Message
	pages   map[target.ID]*setup
	// browsers are the Browsers by their browser contexts.
	browsers map[cdp.BrowserContextID]*Browser
	// targets are the pages attached, by session.
	targets map[target.SessionID]attached
	// frames are the Browsers of the frames of their pages, which name the
	// frame a download begins in rather than its browser context.
	frames map[cdp.FrameID]*Browser
	lost   chan struct{} // closed when the connection is gone
}

// attached is a page control is attached to, and its Browser, if any: the
// page the browser started with is no Browser's.
type attached struct {
	id target.ID
	b  *Browser
}

// setup is a page's set-up, done once ready is closed.
type setup struct {
	ready chan struct{}
	st    *tabState
	err   error
}

// devtoolsURL catches the browser's DevTools URL in its output, which
// chromedp keeps to itself.
type devtoolsURL chan string

func (w devtoolsURL) Write(p []byte) (int, error) {
	if u, ok := strings.CutPrefix(string(p), "DevTools listening on "); ok {
		select {
		case w <- strings.TrimSpace(u):
		default:
		}
	}
	return len(p), nil
}

// dialControl connects to the browser at url and attaches to its pages and
// workers, the open ones and those to come.
func dialControl(ctx context.Context, url string) (*control, error) {
	conn, err := chromedp.DialContext(ctx, url)
	if err != nil {
		return nil, err
	}
	c := &control{
		conn:     conn,
		replies:  map[int64]chan *cdproto.Message{},
		pages:    map[target.ID]*setup{},
		browsers: map[cdp.BrowserContextID]*Browser{},
		targets:  map[target.SessionID]attached{},
		frames:   map[cdp.FrameID]*Browser{},
		lost:     make(chan struct{}),
	}
	go c.read()
	// Workers too, which Chrome would otherwise keep waiting for a debugger
	// that never comes.
	attach := target.SetAutoAttach(true, true).WithFlatten(true)
	if err := attach.Do(cdp.WithExecutor(ctx, session{c, ""})); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

// open gives b a browser context of its own and opens its first page there,
// set up as b's Launch says. Its pages may use the clipboard, and its
// downloads go to b.downloadDir.
func (c *control) open(ctx context.Context, b *Browser) (cdp.BrowserContextID, target.ID, error) {
	bctx := cdp.WithExecutor(ctx, session{c, ""})
	id, err := target.CreateBrowserContext().Do(bctx)
	if err != nil {
		return "", "", fmt.Errorf("create browser context: %w", err)
	}
	c.mu.Lock()
	c.browsers[id] = b
	c.mu.Unlock()
	// Plain clipboard-write is what navigator.clipboard.writeText needs; the
	// unsanitized grants cover reading and other formats.
	for _, desc := range []*browser.PermissionDescriptor{
		{Name: "clipboard-read", AllowWithoutSanitization: true},
		{Name: "clipboard-write", AllowWithoutSanitization: true},
		{Name: "clipboard-write"},
	} {
		if err := browser.SetPermission(desc, browser.PermissionSettingGranted).WithBrowserContextID(id).Do(bctx); err != nil {
			return id, "", fmt.Errorf("grant %s: %w", desc.Name, err)
		}
	}
	// Report downloads, and save them under their GUIDs, as Playwright
	// saves them to a temporary directory. Denying them would lose one of a
	// burst now and then.
	if err := browser.SetDownloadBehavior(browser.SetDownloadBehaviorBehaviorAllowAndName).WithBrowserContextID(id).WithDownloadPath(b.downloadDir).WithEventsEnabled(true).Do(bctx); err != nil {
		return id, "", fmt.Errorf("set download behavior: %w", err)
	}
	// Its window is the device's size, as each Browser's own Chrome had
	// launched with it before they shared one. A new context has no window
	// to open a tab in, and Chrome 159 no longer makes one unasked.
	d := b.launch.device()
	first, err := target.CreateTarget("about:blank").WithBrowserContextID(id).WithNewWindow(true).WithWidth(int64(d.Width)).WithHeight(int64(d.Height)).Do(bctx)
	if err != nil {
		return id, "", fmt.Errorf("open the first tab: %w", err)
	}
	return id, first, nil
}

// dispose closes the pages of b's browser context and drops its storage.
func (c *control) dispose(ctx context.Context, b *Browser) error {
	err := target.DisposeBrowserContext(b.browserContext).Do(cdp.WithExecutor(ctx, session{c, ""}))
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.browsers, b.browserContext)
	for f, fb := range c.frames {
		if fb == b {
			delete(c.frames, f)
		}
	}
	return err
}

// close closes the connection and waits for read to stop, which unblocks
// whatever waits on an answer.
func (c *control) close() {
	c.conn.Close()
	<-c.lost
}

// page waits for page id to be set up and returns its state.
func (c *control) page(ctx context.Context, id target.ID) (*tabState, error) {
	s := c.setup(id)
	select {
	case <-s.ready:
		return s.st, s.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// setup is page id's set-up, begun or not.
func (c *control) setup(id target.ID) *setup {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.pages[id]
	if !ok {
		s = &setup{ready: make(chan struct{})}
		c.pages[id] = s
	}
	return s
}

// read handles what the browser sends until the connection is gone.
func (c *control) read() {
	defer close(c.lost)
	for {
		var m cdproto.Message
		if err := c.conn.Read(context.Background(), &m); err != nil {
			return
		}
		if m.ID != 0 {
			c.mu.Lock()
			reply := c.replies[m.ID]
			delete(c.replies, m.ID)
			c.mu.Unlock()
			if reply != nil {
				reply <- &m
			}
			continue
		}
		ev, err := cdproto.UnmarshalMessage(&m, chromedp.DefaultUnmarshalOptions)
		if err != nil {
			continue
		}
		s := session{c, m.SessionID}
		c.mu.Lock()
		from := c.targets[m.SessionID]
		c.mu.Unlock()
		switch ev := ev.(type) {
		case *target.EventAttachedToTarget:
			id := ev.TargetInfo.TargetID
			c.mu.Lock()
			b := c.browsers[ev.TargetInfo.BrowserContextID]
			if ev.TargetInfo.Type != "page" {
				b = nil
			}
			c.targets[ev.SessionID] = attached{id, b}
			if b != nil {
				// A page's main frame has its target's ID.
				c.frames[cdp.FrameID(id)] = b
			}
			c.mu.Unlock()
			if b == nil {
				// A worker, which needs no set-up, or a page of no
				// Browser's: the one the browser started with, or one
				// of a browser context being disposed.
				if ev.WaitingForDebugger {
					go session{c, ev.SessionID}.Execute(context.Background(), runtime.CommandRunIfWaitingForDebugger, nil, nil) //nolint:errcheck // it may be gone
				}
				continue
			}
			if ev.TargetInfo.OpenerID != "" {
				b.popup(id)
			}
			go c.setUp(session{c, ev.SessionID}, id, b.launch, ev.WaitingForDebugger)
		case *target.EventDetachedFromTarget:
			c.mu.Lock()
			gone := c.targets[ev.SessionID]
			delete(c.targets, ev.SessionID)
			delete(c.pages, gone.id)
			delete(c.frames, cdp.FrameID(gone.id))
			c.mu.Unlock()
			if gone.b != nil {
				gone.b.closed(gone.id)
			}
		case *page.EventFrameAttached:
			if from.b != nil {
				c.mu.Lock()
				c.frames[ev.FrameID] = from.b
				c.mu.Unlock()
			}
		case *browser.EventDownloadWillBegin:
			c.mu.Lock()
			b := c.frames[ev.FrameID]
			c.mu.Unlock()
			if b != nil {
				b.downloadBegan(ev.SuggestedFilename)
			}
		case *fetch.EventRequestPaused:
			// Off this loop: a handler may take its time.
			go func() {
				// Each may fail: the page may be gone.
				switch launch := from.b.launch; route(launch, ev.Request.URL) {
				case routeHost:
					_ = s.Execute(context.Background(), fetch.CommandFulfillRequest, answer(launch.Hosts, ev), nil)
				case routeNetwork:
					_ = s.Execute(context.Background(), fetch.CommandContinueRequest, fetch.ContinueRequest(ev.RequestID), nil)
				case routeBlock:
					if launch.Blocked != nil {
						launch.Blocked(ev.Request.URL)
					}
					_ = s.Execute(context.Background(), fetch.CommandFailRequest, fetch.FailRequest(ev.RequestID, network.ErrorReasonBlockedByClient), nil)
				}
			}()
		case *page.EventJavascriptDialogOpening:
			// Close dialogs as Playwright does when no test listens for
			// them: leave the page on beforeunload, cancel alerts, confirms
			// and prompts. Otherwise the page hangs on them.
			go s.Execute(context.Background(), page.CommandHandleJavaScriptDialog, page.HandleJavaScriptDialog(ev.Type == page.DialogTypeBeforeunload), nil) //nolint:errcheck // the page may be gone
		}
	}
}

const (
	routeHost = iota
	routeNetwork
	routeBlock
)

// route says what becomes of a paused request: a Hosts handler answers it,
// the network does, or, outside Origins, nothing does.
func route(launch Launch, url string) int {
	// As Chrome writes it; the handler of a URL that doesn't parse says so.
	origin, rest, _ := strings.Cut(url, "://")
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	origin += "://" + rest
	switch {
	case launch.Hosts[origin] != nil:
		return routeHost
	case len(launch.Origins) == 0 || slices.Contains(launch.Origins, origin):
		return routeNetwork
	}
	return routeBlock
}

// answer runs the hosts handler of a request's origin on it. As
// Playwright does for routed requests, it answers CORS preflights itself,
// allowing what they ask, and lets a page of another origin read a response
// that does not say who may.
func answer(hosts map[string]http.Handler, ev *fetch.EventRequestPaused) *fetch.FulfillRequestParams {
	bad := func(err error) *fetch.FulfillRequestParams {
		return fetch.FulfillRequest(ev.RequestID, http.StatusBadRequest).WithBody(base64.StdEncoding.EncodeToString([]byte(err.Error())))
	}
	var body []byte
	for _, e := range ev.Request.PostDataEntries {
		b, err := base64.StdEncoding.DecodeString(e.Bytes)
		if err != nil {
			return bad(err)
		}
		body = append(body, b...)
	}
	r, err := http.NewRequest(ev.Request.Method, ev.Request.URL, bytes.NewReader(body))
	if err != nil {
		return bad(err)
	}
	// As a server's request has it.
	r.RequestURI = r.URL.RequestURI()
	for k, v := range ev.Request.Headers {
		r.Header.Set(k, fmt.Sprint(v))
	}
	w := httptest.NewRecorder()
	origin, host := r.Header.Get("Origin"), r.URL.Scheme+"://"+r.URL.Host
	// Only a preflight has this header: pages may not set it.
	method := r.Header.Get("Access-Control-Request-Method")
	preflight := r.Method == http.MethodOptions && method != ""
	if preflight {
		w.Header().Set("Access-Control-Allow-Origin", cmp.Or(origin, "*"))
		w.Header().Set("Access-Control-Allow-Methods", method)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if h := r.Header.Get("Access-Control-Request-Headers"); h != "" {
			w.Header().Set("Access-Control-Allow-Headers", h)
		}
		w.WriteHeader(http.StatusNoContent)
	} else {
		hosts[host].ServeHTTP(w, r)
	}
	res := w.Result()
	if h := res.Header; !preflight && origin != "" && origin != host && h.Get("Access-Control-Allow-Origin") == "" {
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Allow-Credentials", "true")
		h.Add("Vary", "Origin")
	}
	var headers []*fetch.HeaderEntry
	for k, vs := range res.Header {
		for _, v := range vs {
			headers = append(headers, &fetch.HeaderEntry{Name: k, Value: v})
		}
	}
	return fetch.FulfillRequest(ev.RequestID, int64(res.StatusCode)).
		WithResponseHeaders(headers).
		WithBody(base64.StdEncoding.EncodeToString(w.Body.Bytes()))
}

// setUp sets a page up as launch says and lets it run.
func (c *control) setUp(s session, id target.ID, launch Launch, paused bool) {
	st := &tabState{session: s}
	// Commands to a paused page may be answered only once it runs, so send
	// them all, then the one that lets it run, then wait for the answers.
	b := &batch{s: s}
	ctx, cancel := context.WithTimeout(context.Background(), defaultStepTimeout)
	defer cancel()
	err := setUpTab(cdp.WithExecutor(ctx, b), launch, st)
	// Even when set-up failed: no page may stay paused.
	if paused {
		b.Execute(ctx, runtime.CommandRunIfWaitingForDebugger, nil, nil) //nolint:errcheck // send errors come back from wait
	}
	if err == nil {
		err = b.wait(ctx)
	}
	set := c.setup(id)
	set.st, set.err = st, err
	close(set.ready)
}

// session is a session on the control connection; "" is the browser's.
type session struct {
	c  *control
	id target.SessionID
}

// Execute sends a command and waits for its answer, as a cdp.Executor.
func (s session) Execute(ctx context.Context, method string, params, res any) error {
	reply, err := s.send(ctx, method, params)
	if err != nil {
		return err
	}
	return reply(ctx, res)
}

// send sends a command and returns what waits for its answer.
func (s session) send(ctx context.Context, method string, params any) (func(ctx context.Context, res any) error, error) {
	var buf []byte
	if params != nil {
		var err error
		if buf, err = jsonv2.Marshal(params, chromedp.DefaultMarshalOptions); err != nil {
			return nil, err
		}
	}
	id := s.c.next.Add(1)
	ch := make(chan *cdproto.Message, 1)
	s.c.mu.Lock()
	s.c.replies[id] = ch
	s.c.mu.Unlock()
	s.c.wmu.Lock()
	err := s.c.conn.Write(ctx, &cdproto.Message{ID: id, SessionID: s.id, Method: cdproto.MethodType(method), Params: buf})
	s.c.wmu.Unlock()
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, res any) error {
		select {
		case m := <-ch:
			if m.Error != nil {
				return m.Error
			}
			if res == nil {
				return nil
			}
			return jsonv2.Unmarshal(m.Result, res, chromedp.DefaultUnmarshalOptions)
		case <-s.c.lost:
			return errors.New("lost the browser")
		case <-ctx.Done():
			return ctx.Err()
		}
	}, nil
}

// batch is a cdp.Executor that sends commands without waiting for their
// answers, which wait collects.
type batch struct {
	s       session
	methods []string
	replies []func(context.Context, any) error
}

func (b *batch) Execute(ctx context.Context, method string, params, res any) error {
	reply, err := b.s.send(ctx, method, params)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	b.methods = append(b.methods, method)
	b.replies = append(b.replies, reply)
	return nil
}

// wait waits for the answers to the commands sent, and returns the first
// error among them, after the command's name.
func (b *batch) wait(ctx context.Context) error {
	var first error
	for i, reply := range b.replies {
		if err := reply(ctx, nil); err != nil && first == nil {
			first = fmt.Errorf("%s: %w", b.methods[i], err)
		}
	}
	return first
}
