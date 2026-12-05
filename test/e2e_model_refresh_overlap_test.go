package test

import (
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestE2EModelRefreshStreamOverlap(t *testing.T) {
	e2e(t, useful(0), `A stream models-changed signal arrives while automatic model discovery is in flight. The page starts with an incomplete empty catalog. Its automatic refresh POST is held until call "release refresh"; it then succeeds with the ready model predictable. A GET while the POST is held returns the old incomplete empty catalog; every GET after release fails with 503. The test controls the stream. window.__modelSignals counts models-changed events seen by the page. Perform the steps in order.
1. Navigate to /new. Call "connections" until it returns "1" and poll eval window.__modelSignals until it equals 1: this is the stream's initial models-changed frame. Call "refresh held" until it returns "true" (allow 30s).
2. Call "signal change". Poll eval window.__modelSignals until it equals 2, then eval await window.__frames() to allow the UI to settle.
3. While the POST is still held, there must not be an enabled, visible button named exactly "Refresh model list" that would do nothing. It is valid for the action to be absent, hidden, or disabled while progress is underway. Check with an eval over all buttons and their bounding boxes and disabled/aria-disabled state.
4. Call "release refresh". Call "failed reconciliation" until it returns "true" (allow 30s): the subsequent catalog GET really failed, including retries. The successful POST result must remain usable despite that failure: the text of ".status-field-model .model-picker" (it need not be visible on a phone) should contain "predictable", no "Refresh model list" or "Add Model" action should be visible, and no model lookup failure message should be visible.`, func(s *shelley) {
		modelProvidersNoModels(s, `, model_discovery_incomplete: true, model_setup_hint: "add_model"`)
		s.initScript(previewPage + `
window.__modelSignals = 0;
const modelOverlapNative = window.EventSource;
window.EventSource = class extends modelOverlapNative {
  constructor(url, options) {
    super(url, options);
    this.addEventListener('message', event => { if (JSON.parse(event.data).models_changed) window.__modelSignals++; });
  }
};`)
		ps := &previewStream{s: s}
		s.route("GET /api/stream2", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			rc := http.NewResponseController(w)
			rc.Flush()
			conn := &previewConn{events: make(chan string, 10), end: make(chan struct{})}
			ps.mu.Lock()
			ps.conns = append(ps.conns, conn)
			ps.mu.Unlock()
			// The real stream starts with models_changed; omit ui_build so
			// this fixture does not exercise the unrelated stale-build notice.
			fmt.Fprint(w, "data: {\"models_changed\":true}\n\n")
			rc.Flush()
			for {
				select {
				case event := <-conn.events:
					fmt.Fprint(w, event)
					rc.Flush()
				case <-r.Context().Done():
					return
				}
			}
		})
		s.call("connections", func() string {
			ps.mu.Lock()
			defer ps.mu.Unlock()
			return strconv.Itoa(len(ps.conns))
		})
		s.call("signal change", func() string {
			ps.send(0, map[string]any{"models_changed": true})
			return "sent"
		})
		held := s.signal("refresh held")
		release := s.gate("release refresh")
		var completed atomic.Bool
		var failures atomic.Int32
		s.call("failed reconciliation", func() string { return strconv.FormatBool(failures.Load() >= 2) })
		s.route("GET /api/models", func(w http.ResponseWriter, r *http.Request) {
			if completed.Load() {
				failures.Add(1)
				http.Error(w, "catalog unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("X-Shelley-Model-Discovery-Incomplete", "true")
			writeJSON(w, []any{})
		})
		s.route("POST /api/models/refresh", func(w http.ResponseWriter, r *http.Request) {
			held.Store(true)
			if !release.wait(r) {
				return
			}
			completed.Store(true)
			writeJSON(w, []any{map[string]any{"id": "predictable", "display_name": "predictable", "ready": true}})
		})
	})
}
