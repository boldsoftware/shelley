// Package browse provides browser automation tools for the agent
package browse

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/tracing"
	"github.com/chromedp/chromedp"
	"github.com/google/uuid"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/llm/imageutil"
)

// ScreenshotDir is the directory where screenshots are stored
const ScreenshotDir = "/tmp/shelley-screenshots"

// UploadDir is the directory where files uploaded via /api/upload are stored.
// Kept distinct from ScreenshotDir so that browser-tool screenshots and
// user-uploaded files don't get mixed up in one bucket.
const UploadDir = "/tmp/shelley-uploads"

// DownloadDir is the directory where downloads are stored
const DownloadDir = "/tmp/shelley-downloads"

// ConsoleLogsDir is the directory where large console logs are stored
const ConsoleLogsDir = "/tmp/shelley-console-logs"

// ConsoleLogSizeThreshold is the size in bytes above which console logs are written to a file
const ConsoleLogSizeThreshold = 1024

// DefaultIdleTimeout is how long to wait before shutting down an idle browser
const DefaultIdleTimeout = 30 * time.Minute

// DownloadInfo tracks information about a completed download
type DownloadInfo struct {
	GUID              string
	URL               string
	SuggestedFilename string
	FinalPath         string
	Generation        uint64
	Completed         bool
	Error             string
}

// BrowseTools contains all browser tools and manages a shared browser instance
type BrowseTools struct {
	ctx              context.Context
	allocCtx         context.Context
	allocCancel      context.CancelFunc
	browserCtx       context.Context
	browserCtxCancel context.CancelFunc
	mux              sync.Mutex
	// Console logs storage
	consoleLogs      []*runtime.EventConsoleAPICalled
	consoleLogsMutex sync.Mutex
	maxConsoleLogs   int
	// Idle timeout management
	idleTimeout time.Duration
	idleTimer   *time.Timer
	// Download tracking
	downloads          map[string]*DownloadInfo // keyed by GUID
	downloadsMutex     sync.Mutex
	downloadActionMu   sync.Mutex
	downloadGeneration uint64
	downloadCond       *sync.Cond
	// Network monitoring
	networkEnabled     bool
	networkRequests    []*NetworkRequest
	networkMutex       sync.Mutex
	maxNetworkRequests int
	// Profiling state
	profilingActive bool
	tracingActive   bool
	traceEvents     []json.RawMessage
	traceCompleteCh chan struct{}
	traceMutex      sync.Mutex
	// Screencast state
	screencast screencastState
	// media is the session's CSS media emulation, and mediaGen counts changes
	// to it; mediaSent is the latest change Chrome has confirmed, mediaShown
	// the latest the page has finished rendering. All guarded by mux. Changes,
	// and screenshots so their label matches, also hold mediaMu; sends hold the
	// mediaSync semaphore. See emulatedMedia.
	media                           emulatedMedia
	mediaGen, mediaSent, mediaShown uint64
	mediaMu                         sync.Mutex
	mediaSync                       chan struct{}
	// browserCmd is the headless-shell *exec.Cmd, captured via
	// chromedp.ModifyCmdFunc so we can kill its process group on shutdown.
	browserCmd *exec.Cmd
}

// NewBrowseTools creates a new set of browser automation tools.
// idleTimeout is how long to wait before shutting down an idle browser (0 uses default).
func NewBrowseTools(ctx context.Context, idleTimeout time.Duration) *BrowseTools {
	if idleTimeout <= 0 {
		idleTimeout = DefaultIdleTimeout
	}
	for _, dir := range []string{ScreenshotDir, UploadDir, DownloadDir, ConsoleLogsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Printf("Failed to create directory %s: %v", dir, err)
		}
	}

	bt := &BrowseTools{
		ctx:            ctx,
		consoleLogs:    make([]*runtime.EventConsoleAPICalled, 0),
		maxConsoleLogs: 100,
		idleTimeout:    idleTimeout,
		downloads:      make(map[string]*DownloadInfo),
		mediaSync:      make(chan struct{}, 1),
	}
	bt.downloadCond = sync.NewCond(&bt.downloadsMutex)
	return bt
}

// GetBrowserContext returns the browser context, initializing if needed and resetting the idle timer.
func (b *BrowseTools) GetBrowserContext() (context.Context, error) {
	b.mux.Lock()
	defer b.mux.Unlock()

	// If browser exists, check if it's still alive
	if b.browserCtx != nil {
		// Check if the browser context has been cancelled (e.g., due to crash)
		if b.browserCtx.Err() != nil {
			log.Printf("Browser context is dead (err: %v), restarting browser", b.browserCtx.Err())
			b.closeBrowserLocked()
			// Fall through to create a new browser
		} else {
			b.resetIdleTimerLocked()
			return b.browserCtx, nil
		}
	}

	// Initialize a new browser
	opts := chromedp.DefaultExecAllocatorOptions[:]
	opts = append(opts, chromedp.NoSandbox)
	opts = append(opts, chromedp.WSURLReadTimeout(60*time.Second))
	// Disable WebAuthn to prevent segfaults on FIDO/WebAuthn sites (issue #78)
	// Must include all default disabled features plus WebAuthentication
	// (chromedp v0.14.1 defaults: site-per-process,Translate,BlinkGenPropertyTrees)
	opts = append(opts, chromedp.Flag("disable-features",
		"site-per-process,Translate,BlinkGenPropertyTrees,WebAuthentication"))

	// Capture the *exec.Cmd headless-shell is launched with so closeBrowserLocked
	// can kill the whole process group. headless-shell forks zygote, renderers,
	// GPU and utility processes; chromedp's default cancel only SIGKILLs the
	// direct child, leaving descendants orphaned to PID 1. ModifyCmdFunc also
	// replaces chromedp's default cmd setup, so configureBrowserCmd re-applies
	// Pdeathsig and adds Setpgid for clean group kill.
	// ModifyCmdFunc runs synchronously on the chromedp.Run goroutine before
	// cmd.Start, so a plain pointer assignment is enough — Run returns after
	// the browser is up, so by the time we read capturedCmd below the function
	// has already finished.
	var capturedCmd *exec.Cmd
	opts = append(opts, chromedp.ModifyCmdFunc(func(cmd *exec.Cmd) {
		configureBrowserCmd(cmd)
		capturedCmd = cmd
	}))

	// killCapturedGroup is shared between error paths and the success path so
	// every exit from this function reaps the headless-shell process group.
	killCapturedGroup := func() {
		if capturedCmd != nil && capturedCmd.Process != nil {
			killBrowserProcessGroup(capturedCmd.Process.Pid)
		}
	}

	allocCtx, allocCancel := chromedp.NewExecAllocator(b.ctx, opts...)
	browserCtx, browserCancel := chromedp.NewContext(
		allocCtx,
		chromedp.WithLogf(log.Printf),
		chromedp.WithErrorf(log.Printf),
		chromedp.WithBrowserOption(chromedp.WithDialTimeout(60*time.Second)),
	)
	documents := &navigationDocuments{changed: make(chan struct{}, 1)}
	browserCtx = context.WithValue(browserCtx, navigationDocumentsKey{}, documents)
	chromedp.ListenTarget(browserCtx, documents.observe)

	// Set up event listeners for console logs, downloads, network, and tracing.
	// All listeners are registered once at browser startup and gated by enable flags.
	chromedp.ListenTarget(browserCtx, b.handleBrowserEvent)

	// Start the browser
	if err := chromedp.Run(browserCtx); err != nil {
		allocCancel()
		killCapturedGroup()
		return nil, fmt.Errorf("failed to start browser (please apt install chromium or equivalent): %w", err)
	}

	// Set default viewport size to 1280x720 (16:9 widescreen)
	if err := chromedp.Run(browserCtx, chromedp.EmulateViewport(1280, 720)); err != nil {
		browserCancel()
		allocCancel()
		killCapturedGroup()
		return nil, fmt.Errorf("failed to set default viewport: %w", err)
	}

	// Configure download behavior to allow downloads and emit events
	if err := chromedp.Run(
		browserCtx,
		browser.SetDownloadBehavior(browser.SetDownloadBehaviorBehaviorAllowAndName).
			WithDownloadPath(DownloadDir).
			WithEventsEnabled(true),
	); err != nil {
		browserCancel()
		allocCancel()
		killCapturedGroup()
		return nil, fmt.Errorf("failed to configure download behavior: %w", err)
	}

	if err := chromedp.Run(browserCtx, b.media.action()); err != nil {
		browserCancel()
		allocCancel()
		killCapturedGroup()
		return nil, fmt.Errorf("failed to apply media emulation: %w", err)
	}
	b.mediaSent, b.mediaShown = b.mediaGen, b.mediaGen

	b.allocCtx = allocCtx
	b.allocCancel = allocCancel
	b.browserCtx = browserCtx
	b.browserCtxCancel = browserCancel
	b.browserCmd = capturedCmd

	b.resetIdleTimerLocked()

	return b.browserCtx, nil
}

// resetIdleTimerLocked resets or starts the idle timer. Caller must hold b.mux.
func (b *BrowseTools) resetIdleTimerLocked() {
	if b.idleTimer != nil {
		b.idleTimer.Stop()
	}
	b.idleTimer = time.AfterFunc(b.idleTimeout, b.idleShutdown)
}

// idleShutdown is called when the idle timer fires
func (b *BrowseTools) idleShutdown() {
	b.mux.Lock()
	defer b.mux.Unlock()

	if b.browserCtx == nil {
		return
	}

	log.Printf("Browser idle for %v, shutting down", b.idleTimeout)
	b.closeBrowserLocked()
}

// closeBrowserLocked shuts down the browser. Caller must hold b.mux.
// It extracts the cancel functions and clears state under the lock,
// then releases the lock to call the cancel functions (which may block
// waiting for the chrome process to exit).
func (b *BrowseTools) closeBrowserLocked() {
	// Stop any active screencast before tearing down the browser.
	// If another caller already claimed the stop, wait for it instead of
	// replaying a completed recording error as a new shutdown failure.
	sc := &b.screencast
	sc.mu.Lock()
	var resources *screencastStopResources
	if sc.active {
		resources = sc.claimStopLocked()
	}
	result := sc.stop
	sc.mu.Unlock()
	if resources != nil {
		if err := b.finishScreencastStop(resources); err != nil {
			log.Printf("screencast: browser shutdown failed to finalize recording: %v", err)
		}
	} else if result != nil {
		<-result.done
	}

	if b.idleTimer != nil {
		b.idleTimer.Stop()
		b.idleTimer = nil
	}

	browserCancel := b.browserCtxCancel
	allocCancel := b.allocCancel
	browserCmd := b.browserCmd
	b.browserCtxCancel = nil
	b.allocCancel = nil
	b.browserCtx = nil
	b.allocCtx = nil
	b.browserCmd = nil

	// Release the lock before calling cancel functions. allocCancel in
	// particular can block waiting for the chrome process to exit, and
	// holding the mux would prevent GetBrowserContext from proceeding
	// (it would see browserCtx == nil and start a new browser).
	b.mux.Unlock()
	defer b.mux.Lock()

	if browserCancel != nil {
		browserCancel()
	}
	if allocCancel != nil {
		allocCancel()
	}
	// chromedp's allocCancel relies on context cancellation propagating SIGKILL
	// only to headless-shell's direct process. Renderers, GPU, utility, and
	// zygote children get reparented to PID 1 and continue running. Since we
	// launched headless-shell in its own process group (Setpgid), we can
	// SIGKILL the entire group to guarantee no leaks.
	if browserCmd != nil && browserCmd.Process != nil {
		killBrowserProcessGroup(browserCmd.Process.Pid)
	}
}

// Close shuts down the browser
func (b *BrowseTools) Close() {
	b.mux.Lock()
	defer b.mux.Unlock()
	b.closeBrowserLocked()
}

// handleBrowserEvent is the unified event handler for all CDP events.
func (b *BrowseTools) handleBrowserEvent(ev any) {
	switch e := ev.(type) {
	case *runtime.EventConsoleAPICalled:
		b.captureConsoleLog(e)
	case *browser.EventDownloadWillBegin:
		b.handleDownloadWillBegin(e)
	case *browser.EventDownloadProgress:
		b.handleDownloadProgress(e)
	case *network.EventRequestWillBeSent:
		b.captureNetworkRequest(e)
	case *network.EventResponseReceived:
		b.captureNetworkResponse(e)
	case *network.EventLoadingFinished:
		b.captureNetworkFinished(e)
	case *page.EventScreencastFrame:
		b.handleScreencastFrame(e)
	case *tracing.EventDataCollected:
		b.traceMutex.Lock()
		if b.tracingActive {
			for _, v := range e.Value {
				b.traceEvents = append(b.traceEvents, json.RawMessage(v))
			}
		}
		b.traceMutex.Unlock()
	case *tracing.EventTracingComplete:
		b.traceMutex.Lock()
		if b.traceCompleteCh != nil {
			select {
			case b.traceCompleteCh <- struct{}{}:
			default:
			}
		}
		b.traceMutex.Unlock()
	}
}

// navigateInput is the input for the navigate action.
type navigateInput struct {
	Expression string
	Await      *bool
	URL        string `json:"url"`
	Timeout    string `json:"timeout,omitempty"`
}

type navigationDocumentsKey struct{}

type navigationDocument struct {
	frame   cdp.FrameID
	loader  cdp.LoaderID
	world   string
	commit  uint64
	loaded  bool
	invalid bool
}

type navigationDocuments struct {
	mu      sync.Mutex
	current navigationDocument
	changed chan struct{}
}

func (d *navigationDocuments) observe(event any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	current := &d.current
	switch e := event.(type) {
	case *page.EventFrameNavigated:
		if e.Frame.ParentID != "" {
			return
		}
		// Chromium reports the new loader before creating its main-world context.
		*current = navigationDocument{frame: e.Frame.ID, loader: e.Frame.LoaderID, commit: current.commit + 1}
	case *runtime.EventExecutionContextCreated:
		var aux struct {
			Default bool        `json:"isDefault"`
			Frame   cdp.FrameID `json:"frameId"`
		}
		if json.Unmarshal(e.Context.AuxData, &aux) != nil || !aux.Default || aux.Frame == "" {
			return
		}
		if current.frame == "" {
			// Runtime is enabled on the initial blank tab before Page sends its lifecycle events.
			current.frame = aux.Frame
		}
		if aux.Frame != current.frame || current.world != "" || current.invalid {
			return
		}
		current.world = e.Context.UniqueID
	case *runtime.EventExecutionContextsCleared:
		if current.world == "" {
			return
		}
		current.invalid = true
	case *runtime.EventExecutionContextDestroyed:
		if current.world == "" || current.world != e.ExecutionContextUniqueID {
			return
		}
		current.invalid = true
	case *page.EventDocumentOpened:
		if e.Frame.ID != current.frame {
			return
		}
		current.invalid = true
	case *page.EventLifecycleEvent:
		if e.FrameID != current.frame {
			return
		}
		if e.Name == "commit" && current.commit == 0 {
			current.loader = e.LoaderID
		}
		if e.Name == "load" && e.LoaderID == current.loader {
			current.loaded = true
		}
	default:
		return
	}
	d.signalChange()
}

func (d *navigationDocuments) signalChange() {
	select {
	case d.changed <- struct{}{}:
	default:
	}
}

func (d *navigationDocuments) snapshot() navigationDocument {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.current
}

type navigationLoadError string

func (e navigationLoadError) Error() string { return "page load error " + string(e) }

// watchDocumentRequests retains outcomes that may arrive before Page.navigate returns its loader.
func watchDocumentRequests(ctx context.Context, changed func()) func(cdp.FrameID, cdp.LoaderID) (bool, error) {
	type request struct {
		frame   cdp.FrameID
		loader  cdp.LoaderID
		pending bool
		err     error
	}
	requests := make(map[network.RequestID]request)
	var mu sync.Mutex
	complete := func(id network.RequestID, err error) {
		if req, ok := requests[id]; ok {
			req.pending, req.err = false, err
			requests[id] = req
			changed()
		}
	}
	chromedp.ListenTarget(ctx, func(event any) {
		mu.Lock()
		defer mu.Unlock()
		switch e := event.(type) {
		case *network.EventRequestWillBeSent:
			if e.Type == network.ResourceTypeDocument && e.LoaderID != "" {
				requests[e.RequestID] = request{frame: e.FrameID, loader: e.LoaderID, pending: true}
				changed()
			}
		case *network.EventLoadingFinished:
			complete(e.RequestID, nil)
		case *network.EventLoadingFailed:
			complete(e.RequestID, navigationLoadError(e.ErrorText))
		}
	})
	return func(frame cdp.FrameID, loader cdp.LoaderID) (pending bool, err error) {
		mu.Lock()
		defer mu.Unlock()
		for _, req := range requests {
			if req.frame == frame && req.loader == loader {
				if req.err != nil {
					return false, req.err
				}
				pending = pending || req.pending
			}
		}
		return pending, nil
	}
}

func navigateDocument(ctx context.Context, url string) (navigationDocument, error) {
	documents := ctx.Value(navigationDocumentsKey{}).(*navigationDocuments)
	before := documents.snapshot()
	eventsCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	requestOutcome := watchDocumentRequests(eventsCtx, documents.signalChange)
	frame, loader, errorText, download, err := page.Navigate(url).Do(ctx)
	if err != nil {
		return navigationDocument{}, err
	}
	if errorText != "" {
		return navigationDocument{}, fmt.Errorf("page load error %s", errorText)
	}
	if download {
		return navigationDocument{}, fmt.Errorf("page load error net::ERR_ABORTED (download)")
	}

	for {
		doc := documents.snapshot()
		pending, err := requestOutcome(frame, loader)
		if err != nil {
			return navigationDocument{}, err
		}
		switch {
		case loader == "":
			// Same-document navigation has no new loader. Never adopt a newer document.
			if doc.commit != before.commit || doc.frame != frame || doc.loader == "" ||
				doc.loader != before.loader || doc.world == "" || doc.world != before.world || doc.invalid {
				return navigationDocument{}, fmt.Errorf("navigation document changed")
			}
			return doc, nil
		case doc.commit > before.commit:
			if doc.commit != before.commit+1 || doc.frame != frame || doc.loader != loader || doc.invalid {
				return navigationDocument{}, fmt.Errorf("navigation document changed")
			}
			// The lifecycle load event may precede the request's terminal event.
			if doc.loaded && doc.world != "" && !pending {
				return doc, nil
			}
		}
		select {
		case <-ctx.Done():
			return navigationDocument{}, ctx.Err()
		case <-documents.changed:
		}
	}
}

func (d navigationDocument) evaluate(ctx context.Context, input evalInput, result *any) error {
	tree, err := page.GetFrameTree().Do(ctx)
	if err != nil {
		return err
	}
	current := ctx.Value(navigationDocumentsKey{}).(*navigationDocuments).snapshot()
	if d.world == "" || current.invalid || current.commit != d.commit || current.world != d.world ||
		tree.Frame.ID != d.frame || tree.Frame.LoaderID != d.loader {
		return fmt.Errorf("navigation document changed")
	}
	return evaluate(input, result, d.world).Do(ctx)
}

func (b *BrowseTools) navigateRun(ctx context.Context, input navigateInput) llm.ToolOut {
	if input.Expression != "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, parseTimeout(input.Timeout))
		defer cancel()
	}
	b.downloadActionMu.Lock()
	defer b.downloadActionMu.Unlock()
	if err := ctx.Err(); err != nil {
		return llm.ErrorToolOut(err)
	}
	generation := b.beginDownloadAction()

	actions := []chromedp.Action{chromedp.Navigate(input.URL), chromedp.WaitReady("body")}
	var result any
	var loaded bool
	if input.Expression != "" {
		actions = []chromedp.Action{chromedp.ActionFunc(func(ctx context.Context) error {
			doc, err := navigateDocument(ctx, input.URL)
			if err != nil {
				return err
			}
			if err := chromedp.WaitReady("body").Do(ctx); err != nil {
				return err
			}
			loaded = true
			return doc.evaluate(ctx, evalInput{Expression: input.Expression, Await: input.Await}, &result)
		})}
	}
	err := b.browserRun(ctx, input.Timeout, "", actions...)
	if err != nil {
		if loaded {
			return b.errorWithDownloads(fmt.Errorf("page loaded; expression failed: %w", err), generation)
		}
		// Navigation to download URLs fails with ERR_ABORTED, but the download may have succeeded.
		// Wait briefly for download events to be processed, then check if we got any downloads.
		if _, requestFailed := err.(navigationLoadError); !requestFailed && strings.Contains(err.Error(), "net::ERR_ABORTED") {
			select {
			case <-ctx.Done():
				return b.errorWithDownloads(ctx.Err(), generation)
			case <-time.After(500 * time.Millisecond):
			}
			downloads := b.GetRecentDownloads(generation)
			if len(downloads) > 0 {
				return llm.ToolOut{LLMContent: llm.TextContent("Navigation triggered download(s):" + formatDownloads(downloads))}
			}
		}
		return b.errorWithDownloads(err, generation)
	}

	if input.Expression != "" {
		message, err := evalMessage(result)
		if err != nil {
			return b.errorWithDownloads(fmt.Errorf("page loaded; expression failed: %w", err), generation)
		}
		return b.toolOutWithDownloads(message, generation)
	}
	return b.toolOutWithDownloads("done", generation)
}

type resizeInput struct {
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Timeout string `json:"timeout,omitempty"`
}

func (b *BrowseTools) resizeRun(ctx context.Context, input resizeInput) llm.ToolOut {
	if input.Width <= 0 || input.Height <= 0 {
		return llm.ErrorToolOut(fmt.Errorf("invalid dimensions: width and height must be positive"))
	}

	if err := b.browserRun(ctx, input.Timeout, "", chromedp.EmulateViewport(int64(input.Width), int64(input.Height))); err != nil {
		return llm.ErrorToolOut(err)
	}

	return llm.ToolOut{LLMContent: llm.TextContent("done")}
}

type evalInput struct {
	Expression string `json:"expression"`
	Timeout    string `json:"timeout,omitempty"`
	Await      *bool  `json:"await,omitempty"`
}

func (b *BrowseTools) evalRun(ctx context.Context, input evalInput) llm.ToolOut {
	b.downloadActionMu.Lock()
	defer b.downloadActionMu.Unlock()
	if err := ctx.Err(); err != nil {
		return llm.ErrorToolOut(err)
	}
	generation := b.beginDownloadAction()

	input.Expression = callLiteral(input.Expression)
	var remote *runtime.RemoteObject
	if err := b.browserRun(ctx, input.Timeout, "", evaluate(input, &remote, "")); err != nil {
		return b.errorWithDownloads(err, generation)
	}
	if remote.Type == runtime.TypeFunction {
		return b.toolOutWithDownloads("Eval returned a function value, not page evidence. It was not automatically called.", generation)
	}
	var result any
	if remote.Value != nil {
		if err := json.Unmarshal(remote.Value, &result); err != nil {
			return b.errorWithDownloads(err, generation)
		}
	}
	message, err := evalMessage(result)
	if err != nil {
		return b.errorWithDownloads(err, generation)
	}
	return b.toolOutWithDownloads(message, generation)
}

func evaluate(input evalInput, result any, world string) chromedp.EvaluateAction {
	return chromedp.Evaluate(input.Expression, result, func(p *runtime.EvaluateParams) *runtime.EvaluateParams {
		if world != "" {
			p = p.WithUniqueContextID(world)
		}
		return p.WithReturnByValue(true).WithAwaitPromise(input.Await == nil || *input.Await)
	})
}

func evalMessage(result any) (string, error) {
	// Return the result as JSON
	response, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("failed to marshal response: %w", err)
	}

	// If output exceeds threshold, write to file
	if len(response) > ConsoleLogSizeThreshold {
		filename := fmt.Sprintf("js_result_%s.json", uuid.New().String()[:8])
		filePath := filepath.Join(ConsoleLogsDir, filename)
		if err := os.WriteFile(filePath, response, 0o644); err != nil {
			return "", fmt.Errorf("failed to write JS result to file: %w", err)
		}
		return fmt.Sprintf(
			"JavaScript result (%d bytes) written to: %s\nUse `cat %s` to view the full content.",
			len(response), filePath, filePath,
		), nil
	}

	return "<javascript_result>" + string(response) + "</javascript_result>", nil
}

type screenshotInput struct {
	Selector string `json:"selector,omitempty"`
	Timeout  string `json:"timeout,omitempty"`
}

func (b *BrowseTools) screenshotRun(ctx context.Context, input screenshotInput) llm.ToolOut {
	var buf []byte
	// Let a theme change finish rendering first.
	actions := []chromedp.Action{b.settleMedia()}

	if input.Selector != "" {
		// Take screenshot of specific element
		actions = append(
			actions,
			chromedp.WaitReady(input.Selector, chromedp.ByQuery),
			chromedp.Screenshot(input.Selector, &buf, chromedp.ByQuery, chromedp.NodeVisible),
		)
	} else {
		// Take full page screenshot
		actions = append(actions, chromedp.CaptureScreenshot(&buf))
	}

	// Hold off media changes so the label below matches the capture.
	b.mediaMu.Lock()
	err := b.browserRun(ctx, input.Timeout, "", actions...)
	b.mux.Lock()
	colorScheme := b.media.ColorScheme
	b.mux.Unlock()
	b.mediaMu.Unlock()
	if err != nil {
		return llm.ErrorToolOut(err)
	}

	// Save the screenshot and get its ID for potential future reference
	id := b.SaveScreenshot(buf)
	if id == "" {
		return llm.ErrorToolOut(fmt.Errorf("failed to save screenshot"))
	}

	// Get the full path to the screenshot
	screenshotPath := GetScreenshotPath(id)

	display := map[string]any{
		"type":     "screenshot",
		"id":       id,
		"url":      "/api/read?path=" + url.QueryEscape(screenshotPath),
		"path":     screenshotPath,
		"selector": input.Selector,
	}
	description := "Screenshot taken"
	if colorScheme != "" {
		display["color_scheme"] = colorScheme
		description += " with prefers-color-scheme: " + colorScheme
	}
	description += fmt.Sprintf(" (saved as %s)", screenshotPath)

	// Dimensions of the file at "path", which may differ from the (possibly
	// downscaled) copy sent to the model. The UI reports image comments in
	// these coordinates so a region the user marks can be cropped out of the
	// file the header names. Omitted rather than fatal when they can't be read:
	// the screenshot itself is fine and useful, and the UI falls back to the
	// rendered image's coordinates (stating them in the comment either way).
	// Same choice as readImageDisplay.
	if w, h, err := imageutil.DecodeDisplayDimensions(buf); err == nil {
		display["source_width"] = w
		display["source_height"] = h
	}

	// If the model can't consume image inputs (e.g. GLM 5.2), don't send the
	// image content — the API would reject the request. The screenshot still
	// gets saved to disk and shown in the UI via Display; the model just gets
	// a text note with the path. A nil service (tests, ad-hoc callers) is
	// treated as image-capable.
	if svc := llm.ServiceFromContext(ctx); svc != nil && !svc.SupportsImages() {
		return llm.ToolOut{LLMContent: llm.TextContent(description), Display: display}
	}

	// Fit the screenshot inside the model's per-image limits. The full-size
	// PNG stays on disk at screenshotPath; only the LLM-facing copy is
	// (potentially) downscaled. A byte-overflow that can't be fixed by
	// downscaling produces an error so we never send a request the API will
	// reject.
	maxDimension, maxBytes := imageLimits(ctx)
	prepared, err := imageutil.Prepare(buf, screenshotPath, maxDimension, maxBytes)
	if err != nil {
		return llm.ErrorToolOut(err)
	}

	base64Data := base64.StdEncoding.EncodeToString(prepared.Data)

	if prepared.Resized {
		description += " [resized to fit model limits]"
	}

	return llm.ToolOut{LLMContent: []llm.Content{
		{
			Type: llm.ContentTypeText,
			Text: description,
		},
		{
			Type:          llm.ContentTypeText,
			MediaType:     prepared.MediaType,
			Data:          base64Data,
			DisplayWidth:  prepared.Width,
			DisplayHeight: prepared.Height,
		},
	}, Display: display}
}

// GetTools returns all browser tools. Emulation, network, accessibility, and
// profiling are folded into the single combined "browser" tool via its
// "action" field (emulate_*, network_*, accessibility_*, profile_*), so only
// the combined tool and read_image are exposed as top-level tools.
func (b *BrowseTools) GetTools() []*llm.Tool {
	return []*llm.Tool{
		b.CombinedTool(),
		b.ReadImageTool(),
	}
}

var combinedBrowserActions = []string{
	"navigate", "eval", "resize", "screenshot", "pdf", "console_logs", "clear_console_logs",
	"screencast_start", "screencast_stop", "screencast_status",
	"emulate_help", "emulate_device", "emulate_custom", "emulate_reset", "emulate_color_scheme", "emulate_media",
	"network_help", "network_enable", "network_disable", "network_get_log", "network_clear", "network_cookies", "network_clear_cache",
	"accessibility_help", "accessibility_tree", "accessibility_query", "accessibility_node",
	"profile_help", "profile_metrics", "profile_cpu_start", "profile_cpu_stop", "profile_trace_start", "profile_trace_stop", "profile_coverage_start", "profile_coverage_stop",
}

// CombinedTool returns a single tool that handles all browser actions via an "action" field.
func (b *BrowseTools) CombinedTool() *llm.Tool {
	description := `Automate the browser by setting action and its named JSON fields below.
If you already know what to read after an action, do that read before handing
control back. In eval, act once and return the page's answer, not "clicked".
For delayed updates, wait on the read, not another click. With navigate, use
its expression for a known read, or send a known screenshot in the same response.
If the page determines the next decision, inspect it first. Once the observed
state answers the user, reply.

Signatures show accepted parameters; ? marks optional fields. Types and defaults
are in the schema.

- navigate(url, expression?, await?, timeout?): load a page and wait for it. When expression is provided, evaluate that JavaScript on the loaded page and return its result; await defaults to true. Return an object for several checks, e.g. ({url: location.href, title: document.title}).
- eval(expression, await?, timeout?): run JavaScript in the page, e.g. to click,
  type, read, scroll, or wait for selectors. A standalone zero-parameter function
  literal, such as async () => { ... }, is called once. Function references are not.
- resize(width, height, timeout?): set viewport size.
- screenshot(selector?, timeout?): capture the page or an element; shows the image to the user.
- pdf(timeout?): print the current page (navigate first; file:// URLs work) to a
  PDF with backgrounds. CSS @page rules override the default: Letter portrait,
  0.4in margins.
- console_logs(limit?): read captured console logs.
- clear_console_logs(): clear captured console logs.
- screencast_start(format?, quality?, max_width?, max_height?, every_nth_frame?):
  record an MP4; auto-stops after 30 minutes or 10000 frames.
- screencast_stop(): stop recording; return the MP4 path and frame count.
- screencast_status(): check recording progress.

Device/display emulation, network monitoring, accessibility, and profiling:
- emulate_device(device)
- emulate_custom(width, height, device_scale_factor?, mobile?, touch?)
- emulate_color_scheme(color_scheme): set prefers-color-scheme to light or dark (the OS
  dark mode setting) for this and later pages until changed; system clears it (headless
  Chromium reports light). Pages that choose their theme only on load need a navigate.
  To check both themes, screenshot after each setting.
- emulate_media(media?)
- network_get_log(limit?, filter?)
- accessibility_tree(depth?)
- accessibility_query(name?, role?): at least one of name or role is required.
- accessibility_node(selector)
- profile_trace_start(categories?)
Other actions in these families take no additional parameters. For details and
examples as needed, use emulate_help, network_help, accessibility_help, or profile_help.`

	actions, err := json.Marshal(combinedBrowserActions)
	if err != nil {
		panic(err)
	}
	schema := fmt.Sprintf(`{
		"type": "object",
		"properties": {
			"action": {
				"type": "string",
				"description": "The browser action to perform",
				"enum": %s
			},
			"url": {
				"type": "string",
				"description": "URL to navigate to (navigate action)"
			},
			"expression": {
				"type": "string",
				"description": "JavaScript to evaluate (required for eval; optional after navigate loads the page). Return the observed result relevant to the request, not an acknowledgment; promises are awaited by default."
			},
			"await": {
				"type": "boolean",
				"description": "Wait for promises to resolve (eval or navigate with expression, default true)"
			},
			"width": {
				"type": "integer",
				"description": "Viewport width in pixels (resize, emulate_custom)"
			},
			"height": {
				"type": "integer",
				"description": "Viewport height in pixels (resize, emulate_custom)"
			},
			"limit": {
				"type": "integer",
				"description": "Max entries to return (console_logs: default 100; network_get_log: default 50)"
			},
			"selector": {
				"type": "string",
				"description": "CSS selector (screenshot: optional element; accessibility_node: required target)"
			},
			"timeout": {
				"type": "string",
				"description": "Timeout as a Go duration string (default: 15s)"
			},
			"format": {
				"type": "string",
				"description": "Image format for screencast frames: 'jpeg' or 'png' (screencast_start action, default 'jpeg')"
			},
			"quality": {
				"type": "integer",
				"description": "Image quality 0-100 for screencast frames (screencast_start action, default 60)"
			},
			"max_width": {
				"type": "integer",
				"description": "Maximum frame width in pixels (screencast_start action, default 1280)"
			},
			"max_height": {
				"type": "integer",
				"description": "Maximum frame height in pixels (screencast_start action, default 720)"
			},
			"every_nth_frame": {
				"type": "integer",
				"description": "Capture every Nth frame (screencast_start action, default 1)"
			},
			"device": {
				"type": "string",
				"description": "Device preset name (emulate_device action)"
			},
			"device_scale_factor": {
				"type": "number",
				"description": "Device scale factor / DPR (emulate_custom action, default 1.0)"
			},
			"mobile": {
				"type": "boolean",
				"description": "Emulate mobile device (emulate_custom action, default false)"
			},
			"touch": {
				"type": "boolean",
				"description": "Enable touch emulation (emulate_custom action, default false)"
			},
			"color_scheme": {
				"type": "string",
				"enum": ["light", "dark", "system"],
				"description": "prefers-color-scheme to emulate; system clears the override (emulate_color_scheme action)"
			},
			"media": {
				"type": "string",
				"description": "CSS media type to emulate: 'print', 'screen', or empty to clear (emulate_media action)"
			},
			"filter": {
				"type": "string",
				"description": "Filter requests by URL substring (network_get_log action)"
			},
			"depth": {
				"type": "integer",
				"description": "Maximum accessibility tree depth (accessibility_tree action, 0=unlimited)"
			},
			"name": {
				"type": "string",
				"description": "Accessible name to search for (accessibility_query action)"
			},
			"role": {
				"type": "string",
				"description": "ARIA role to search for (accessibility_query action)"
			},
			"categories": {
				"type": "string",
				"description": "Comma-separated trace categories (profile_trace_start action, optional)"
			}
		},
		"required": ["action"]
	}`, actions)

	return &llm.Tool{
		Name:        "browser",
		Description: description,
		InputSchema: json.RawMessage(schema),
		Run:         b.runCombinedJSON,
	}
}

func (b *BrowseTools) runCombinedJSON(ctx context.Context, raw json.RawMessage) llm.ToolOut {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return llm.ErrorToolOut(browserShapeError(raw))
	}
	if action, ok := object["action"]; ok && !strings.HasPrefix(strings.TrimSpace(string(action)), `"`) {
		return llm.ErrorfToolOut(`invalid browser call: "action" must be a string, got %s. Resend the same fields with a quoted action name, e.g. "action":"eval". %s`, action, browserExamples)
	}
	var input combinedInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return llm.ErrorToolOut(browserFieldError(err))
	}
	if strings.TrimSpace(input.Action) == "" {
		return llm.ErrorToolOut(missingActionError())
	}
	return b.runCombined(ctx, input)
}

// ReadImageTool returns a standalone tool for reading image files.
func (b *BrowseTools) ReadImageTool() *llm.Tool {
	return &llm.Tool{
		Name:        "read_image",
		Description: "Read an image file (such as a screenshot) and encode it for sending to the LLM",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"path": {
					"type": "string",
					"description": "Path to the image file to read"
				},
				"timeout": {
					"type": "string",
					"description": "Timeout as a Go duration string (default: 15s)"
				}
			},
			"required": ["path"]
		}`),
		Run: llm.RunJSON(b.readImageRun),
	}
}

// combinedInput is the unified input for the combined browser tool.
type combinedInput struct {
	Action        string `json:"action"`
	URL           string `json:"url,omitempty"`
	Expression    string `json:"expression,omitempty"`
	Await         *bool  `json:"await,omitempty"`
	Width         int    `json:"width,omitempty"`
	Height        int    `json:"height,omitempty"`
	Limit         int    `json:"limit,omitempty"`
	Selector      string `json:"selector,omitempty"`
	Timeout       string `json:"timeout,omitempty"`
	Format        string `json:"format,omitempty"`
	Quality       int64  `json:"quality,omitempty"`
	MaxWidth      int64  `json:"max_width,omitempty"`
	MaxHeight     int64  `json:"max_height,omitempty"`
	EveryNthFrame int64  `json:"every_nth_frame,omitempty"`

	// Emulation fields (emulate_* actions).
	Device            string  `json:"device,omitempty"`
	DeviceScaleFactor float64 `json:"device_scale_factor,omitempty"`
	Mobile            bool    `json:"mobile,omitempty"`
	Touch             bool    `json:"touch,omitempty"`
	ColorScheme       string  `json:"color_scheme,omitempty"`
	Media             string  `json:"media,omitempty"`

	// Network fields (network_* actions).
	Filter string `json:"filter,omitempty"`

	// Accessibility fields (accessibility_* actions).
	Depth int    `json:"depth,omitempty"`
	Name  string `json:"name,omitempty"`
	Role  string `json:"role,omitempty"`

	// Profiling fields (profile_* actions).
	Categories string `json:"categories,omitempty"`
}

func (b *BrowseTools) runCombined(ctx context.Context, input combinedInput) llm.ToolOut {
	switch input.Action {
	case "navigate":
		return b.navigateRun(ctx, navigateInput{URL: input.URL, Timeout: input.Timeout, Expression: input.Expression, Await: input.Await})
	case "eval":
		return b.evalRun(ctx, evalInput{Expression: input.Expression, Timeout: input.Timeout, Await: input.Await})
	case "resize":
		return b.resizeRun(ctx, resizeInput{Width: input.Width, Height: input.Height, Timeout: input.Timeout})
	case "screenshot":
		return b.screenshotRun(ctx, screenshotInput{Selector: input.Selector, Timeout: input.Timeout})
	case "pdf":
		return b.pdfRun(ctx, input.Timeout)
	case "console_logs":
		return b.recentConsoleLogsRun(ctx, recentConsoleLogsInput{Limit: input.Limit})
	case "clear_console_logs":
		return b.clearConsoleLogsRun(ctx, clearConsoleLogsInput{})
	case "screencast_start":
		sessionID, err := b.screencastStart(input.Format, input.Quality, input.MaxWidth, input.MaxHeight, input.EveryNthFrame)
		if err != nil {
			return llm.ErrorToolOut(err)
		}
		return llm.ToolOut{LLMContent: llm.TextContent(fmt.Sprintf(
			"Screencast recording to %s (session %s).\nAuto-stops after %v or %d frames. Use screencast_stop to finish.",
			filepath.Join(ScreencastDir, sessionID+".mp4"), sessionID, ScreencastMaxDuration, ScreencastMaxFrames,
		))}
	case "screencast_stop":
		sessionID, outputPath, frameCount, duration, err := b.screencastStop()
		if err != nil {
			return llm.ErrorToolOut(err)
		}
		display := map[string]any{
			"type":        "screencast",
			"session_id":  sessionID,
			"url":         "/api/read?path=" + url.QueryEscape(outputPath),
			"path":        outputPath,
			"frame_count": frameCount,
			"duration":    duration.Round(time.Millisecond).String(),
		}
		return llm.ToolOut{
			LLMContent: llm.TextContent(fmt.Sprintf(
				"Screencast stopped (session %s). %d frames captured over %v.\nMP4 saved to: %s",
				sessionID, frameCount, duration.Round(time.Millisecond), outputPath,
			)),
			Display: display,
		}
	case "screencast_status":
		active, sessionID, frameCount, elapsed := b.screencastStatus()
		if !active {
			return llm.ToolOut{LLMContent: llm.TextContent("No active screencast.")}
		}
		return llm.ToolOut{LLMContent: llm.TextContent(fmt.Sprintf(
			"Screencast active (session %s): %d frames captured, running for %v",
			sessionID, frameCount, elapsed.Round(time.Millisecond),
		))}

	// Emulation actions.
	case "emulate_help":
		return b.emulateHelp()
	case "emulate_device":
		return b.emulateDevice(ctx, emulateInput{Device: input.Device, Timeout: input.Timeout})
	case "emulate_custom":
		return b.emulateCustom(ctx, emulateInput{Width: int64(input.Width), Height: int64(input.Height), DeviceScaleFactor: input.DeviceScaleFactor, Mobile: input.Mobile, Touch: input.Touch, Timeout: input.Timeout})
	case "emulate_reset":
		return b.emulateReset(ctx, input.Timeout)
	case "emulate_color_scheme":
		return b.emulateColorScheme(ctx, emulateInput{ColorScheme: input.ColorScheme, Timeout: input.Timeout})
	case "emulate_media":
		return b.emulateMedia(ctx, emulateInput{Media: input.Media, Timeout: input.Timeout})

	// Network actions.
	case "network_help":
		return b.networkHelpRun()
	case "network_enable":
		return b.networkEnableRun()
	case "network_disable":
		return b.networkDisableRun()
	case "network_get_log":
		return b.networkGetLogRun(input.Limit, input.Filter)
	case "network_clear":
		return b.networkClearRun()
	case "network_cookies":
		return b.networkCookiesRun(ctx, input.Timeout)
	case "network_clear_cache":
		return b.networkClearCacheRun(ctx, input.Timeout)

	// Accessibility actions.
	case "accessibility_help":
		return b.accessibilityHelp()
	case "accessibility_tree":
		return b.accessibilityTree(ctx, input.Timeout, input.Depth)
	case "accessibility_query":
		return b.accessibilityQuery(ctx, input.Timeout, input.Name, input.Role)
	case "accessibility_node":
		return b.accessibilityNode(ctx, input.Timeout, input.Selector)

	// Profiling actions.
	case "profile_help":
		return b.profileHelp()
	case "profile_metrics":
		return b.profileMetrics(ctx, input.Timeout)
	case "profile_cpu_start":
		return b.profileCPUStart(ctx, input.Timeout)
	case "profile_cpu_stop":
		return b.profileCPUStop(ctx, input.Timeout)
	case "profile_trace_start":
		return b.profileTraceStart(ctx, input.Timeout, input.Categories)
	case "profile_trace_stop":
		return b.profileTraceStop(ctx, input.Timeout)
	case "profile_coverage_start":
		return b.profileCoverageStart(ctx, input.Timeout)
	case "profile_coverage_stop":
		return b.profileCoverageStop(ctx, input.Timeout)

	default:
		return llm.ErrorToolOut(unknownActionError(input.Action))
	}
}

// SaveScreenshot saves a screenshot to disk and returns its ID
func (b *BrowseTools) SaveScreenshot(data []byte) string {
	// Generate a unique ID
	id := uuid.New().String()

	if err := os.WriteFile(GetScreenshotPath(id), data, 0o644); err != nil {
		log.Printf("Failed to save screenshot: %v", err)
		return ""
	}
	return id
}

// GetScreenshotPath returns the full path to a screenshot by ID
func GetScreenshotPath(id string) string {
	return filepath.Join(ScreenshotDir, id+".png")
}

type readImageInput struct {
	Path    string `json:"path"`
	Timeout string `json:"timeout,omitempty"`
}

func (b *BrowseTools) readImageRun(ctx context.Context, input readImageInput) llm.ToolOut {
	// Check if the path exists
	if _, err := os.Stat(input.Path); os.IsNotExist(err) {
		return llm.ErrorfToolOut("image file not found: %s", input.Path)
	}

	// Read the file
	imageData, err := os.ReadFile(input.Path)
	if err != nil {
		return llm.ErrorfToolOut("failed to read image file: %w", err)
	}

	maxDimension, maxBytes := imageLimits(ctx)
	prepared, err := imageutil.Prepare(imageData, input.Path, maxDimension, maxBytes)
	if err != nil {
		return llm.ErrorToolOut(err)
	}

	base64Data := base64.StdEncoding.EncodeToString(prepared.Data)

	description := fmt.Sprintf("Image from %s (type: %s)", input.Path, prepared.MediaType)
	if prepared.Converted {
		description += " [converted from HEIC]"
	}
	if prepared.Resized {
		description += " [resized to fit model limits]"
	}

	display, err := readImageDisplay(input.Path, prepared)
	if err != nil {
		return llm.ErrorToolOut(err)
	}

	return llm.ToolOut{LLMContent: []llm.Content{
		{
			Type: llm.ContentTypeText,
			Text: description,
		},
		{
			Type:          llm.ContentTypeText,
			MediaType:     prepared.MediaType,
			Data:          base64Data,
			DisplayWidth:  prepared.Width,
			DisplayHeight: prepared.Height,
		},
	}, Display: display}
}

// readImageDisplay describes the file the tool read for the UI. The path is
// absolute because the UI cites it in image comments and the agent has to be
// able to resolve it. source_* are that file's dimensions, which exceed the
// LLM-facing copy's when the image was downscaled; the UI reports image
// comments in them so a region the user marks crops out of this file. They are
// omitted when unknown -- a format Go can't decode is also one it can't resize,
// so the rendered image is the file itself.
func readImageDisplay(path string, prepared imageutil.Prepared) (map[string]any, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve image path %s: %w", path, err)
	}
	display := map[string]any{
		"type": "read_image",
		"path": abs,
	}
	if prepared.SourceWidth > 0 && prepared.SourceHeight > 0 {
		display["source_width"] = prepared.SourceWidth
		display["source_height"] = prepared.SourceHeight
	}
	// Only when it means something: the UI turns this into an instruction to
	// auto-orient, which for an unrotated image would be noise.
	if prepared.SourceOrientation != imageutil.OrientationNormal {
		display["source_orientation"] = int(prepared.SourceOrientation)
	}
	return display, nil
}

func imageLimits(ctx context.Context) (maxDimension, maxBytes int) {
	svc := llm.ServiceFromContext(ctx)
	if svc == nil {
		return 0, 0
	}
	return svc.MaxImageDimension(), svc.MaxImageBytes()
}

// parseTimeout parses a timeout string and returns a time.Duration
// It returns a default of 5 seconds if the timeout is empty or invalid
func parseTimeout(timeout string) time.Duration {
	dur, err := time.ParseDuration(timeout)
	if err != nil {
		return 15 * time.Second
	}
	return dur
}

func browserActionContext(toolCtx, browserCtx context.Context, timeout string) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(parseTimeout(timeout))
	if toolDeadline, ok := toolCtx.Deadline(); ok && toolDeadline.Before(deadline) {
		deadline = toolDeadline
	}
	actionCtx, cancel := context.WithDeadline(browserCtx, deadline)
	stop := context.AfterFunc(toolCtx, cancel)
	return actionCtx, func() {
		stop()
		cancel()
	}
}

// browserRun runs actions in the shared browser, starting it if needed. The run
// is bounded by the tool call's context and by timeout (see parseTimeout). It
// first sends media emulation Chrome hasn't confirmed (see syncMedia).
// Browser startup errors are returned as is; errors from the actions are
// prefixed with "failMsg: " unless failMsg is empty.
func (b *BrowseTools) browserRun(ctx context.Context, timeout, failMsg string, actions ...chromedp.Action) error {
	browserCtx, err := b.GetBrowserContext()
	if err != nil {
		return err
	}
	actionCtx, cancel := browserActionContext(ctx, browserCtx, timeout)
	defer cancel()
	if err := chromedp.Run(actionCtx, append([]chromedp.Action{b.syncMedia()}, actions...)...); err != nil {
		// Normalize only errors that lost the cause; a wrapped one says where it stopped.
		if toolErr := ctx.Err(); toolErr != nil && !errors.Is(err, toolErr) {
			err = toolErr
		} else if actionErr := actionCtx.Err(); actionErr != nil && !errors.Is(err, actionErr) {
			err = actionErr
		}
		if failMsg != "" {
			return fmt.Errorf("%s: %w", failMsg, err)
		}
		return err
	}
	return nil
}

// captureConsoleLog captures a console log event and stores it
func (b *BrowseTools) captureConsoleLog(e *runtime.EventConsoleAPICalled) {
	// Add to logs with mutex protection
	b.consoleLogsMutex.Lock()
	defer b.consoleLogsMutex.Unlock()

	// Add the log and maintain max size
	b.consoleLogs = append(b.consoleLogs, e)
	if len(b.consoleLogs) > b.maxConsoleLogs {
		b.consoleLogs = b.consoleLogs[len(b.consoleLogs)-b.maxConsoleLogs:]
	}
}

// handleDownloadWillBegin handles the browser download start event
func (b *BrowseTools) handleDownloadWillBegin(e *browser.EventDownloadWillBegin) {
	b.downloadsMutex.Lock()
	defer b.downloadsMutex.Unlock()

	b.downloads[e.GUID] = &DownloadInfo{
		GUID:              e.GUID,
		URL:               e.URL,
		SuggestedFilename: e.SuggestedFilename,
		Generation:        b.downloadGeneration,
	}
}

// handleDownloadProgress handles the browser download progress event
func (b *BrowseTools) handleDownloadProgress(e *browser.EventDownloadProgress) {
	b.downloadsMutex.Lock()
	defer b.downloadsMutex.Unlock()

	info, ok := b.downloads[e.GUID]
	if !ok {
		// Download started before we started tracking, create entry
		info = &DownloadInfo{GUID: e.GUID, Generation: b.downloadGeneration}
		b.downloads[e.GUID] = info
	}

	switch e.State {
	case browser.DownloadProgressStateCompleted:
		info.Completed = true
		// The file is downloaded with GUID as filename, rename to suggested filename with random suffix
		guidPath := filepath.Join(DownloadDir, e.GUID)
		finalName := b.generateDownloadFilename(info.SuggestedFilename)
		finalPath := filepath.Join(DownloadDir, finalName)
		// Retry rename a few times as file might still be being written
		var renamed bool
		for i := 0; i < 10; i++ {
			if err := os.Rename(guidPath, finalPath); err == nil {
				info.FinalPath = finalPath
				renamed = true
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !renamed {
			// File might have different path or couldn't be renamed
			if e.FilePath != "" {
				info.FinalPath = e.FilePath
			} else {
				info.FinalPath = guidPath
			}
		}
		b.downloadCond.Broadcast()
	case browser.DownloadProgressStateCanceled:
		info.Completed = true
		info.Error = "download canceled"
		b.downloadCond.Broadcast()
	}
}

// generateDownloadFilename creates a filename with randomness
func (b *BrowseTools) generateDownloadFilename(suggested string) string {
	if suggested == "" {
		suggested = "download"
	}
	// Extract extension if present
	ext := filepath.Ext(suggested)
	base := strings.TrimSuffix(suggested, ext)
	// Add random suffix
	randomSuffix := uuid.New().String()[:8]
	return fmt.Sprintf("%s_%s%s", base, randomSuffix, ext)
}

func (b *BrowseTools) beginDownloadAction() uint64 {
	b.downloadsMutex.Lock()
	defer b.downloadsMutex.Unlock()
	b.downloadGeneration++
	return b.downloadGeneration
}

// GetRecentDownloads returns completed downloads owned by one browser action
// and clears them from the tracker.
func (b *BrowseTools) GetRecentDownloads(generation uint64) []*DownloadInfo {
	b.downloadsMutex.Lock()
	defer b.downloadsMutex.Unlock()

	var completed []*DownloadInfo
	for guid, info := range b.downloads {
		if info.Completed && info.Generation == generation {
			completed = append(completed, info)
			delete(b.downloads, guid)
		}
	}
	return completed
}

// toolOutWithDownloads creates a tool output that includes downloads owned by
// the current browser action.
func (b *BrowseTools) toolOutWithDownloads(message string, generation uint64) llm.ToolOut {
	downloads := b.GetRecentDownloads(generation)
	if len(downloads) != 0 {
		message += "\n\nDownloads completed:" + formatDownloads(downloads)
	}
	return llm.ToolOut{LLMContent: llm.TextContent(message)}
}

func (b *BrowseTools) errorWithDownloads(err error, generation uint64) llm.ToolOut {
	if downloads := b.GetRecentDownloads(generation); len(downloads) != 0 {
		err = fmt.Errorf("%w\n\nDownloads completed:%s", err, formatDownloads(downloads))
	}
	return llm.ErrorToolOut(err)
}

func formatDownloads(downloads []*DownloadInfo) string {
	var sb strings.Builder
	for _, d := range downloads {
		if d.Error != "" {
			sb.WriteString(fmt.Sprintf("\n  - %s (from %s): ERROR: %s", d.SuggestedFilename, d.URL, d.Error))
		} else {
			sb.WriteString(fmt.Sprintf("\n  - %s (from %s) saved to: %s", d.SuggestedFilename, d.URL, d.FinalPath))
		}
	}
	return sb.String()
}

type recentConsoleLogsInput struct {
	Limit int `json:"limit,omitempty"`
}

func (b *BrowseTools) recentConsoleLogsRun(ctx context.Context, input recentConsoleLogsInput) llm.ToolOut {
	// Ensure browser is initialized
	_, err := b.GetBrowserContext()
	if err != nil {
		return llm.ErrorToolOut(err)
	}

	// Apply limit (default to 100 if not specified)
	limit := 100
	if input.Limit > 0 {
		limit = input.Limit
	}

	// Get console logs with mutex protection
	b.consoleLogsMutex.Lock()
	logs := make([]*runtime.EventConsoleAPICalled, 0, len(b.consoleLogs))
	start := 0
	if len(b.consoleLogs) > limit {
		start = len(b.consoleLogs) - limit
	}
	logs = append(logs, b.consoleLogs[start:]...)
	b.consoleLogsMutex.Unlock()

	// Format the logs as JSON
	logData, err := json.MarshalIndent(logs, "", "  ")
	if err != nil {
		return llm.ErrorfToolOut("failed to serialize logs: %w", err)
	}

	// If output exceeds threshold, write to file
	if len(logData) > ConsoleLogSizeThreshold {
		filename := fmt.Sprintf("console_logs_%s.json", uuid.New().String()[:8])
		filePath := filepath.Join(ConsoleLogsDir, filename)
		if err := os.WriteFile(filePath, logData, 0o644); err != nil {
			return llm.ErrorfToolOut("failed to write console logs to file: %w", err)
		}
		return llm.ToolOut{LLMContent: llm.TextContent(fmt.Sprintf(
			"Retrieved %d console log entries (%d bytes).\nOutput written to: %s\nUse `cat %s` to view the full content.",
			len(logs), len(logData), filePath, filePath,
		))}
	}

	// Format the logs
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Retrieved %d console log entries:\n\n", len(logs)))

	if len(logs) == 0 {
		sb.WriteString("No console logs captured.")
	} else {
		// Add the JSON data for full details
		sb.WriteString(string(logData))
	}

	return llm.ToolOut{LLMContent: llm.TextContent(sb.String())}
}

type clearConsoleLogsInput struct{}

func (b *BrowseTools) clearConsoleLogsRun(ctx context.Context, input clearConsoleLogsInput) llm.ToolOut {
	// Ensure browser is initialized
	_, err := b.GetBrowserContext()
	if err != nil {
		return llm.ErrorToolOut(err)
	}

	// Clear console logs with mutex protection
	b.consoleLogsMutex.Lock()
	logCount := len(b.consoleLogs)
	b.consoleLogs = make([]*runtime.EventConsoleAPICalled, 0)
	b.consoleLogsMutex.Unlock()

	return llm.ToolOut{LLMContent: llm.TextContent(fmt.Sprintf("Cleared %d console log entries.", logCount))}
}
