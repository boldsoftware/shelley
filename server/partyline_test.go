package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// fakePartylined is partylined, as a VM and an external link's holder see
// it: lines to read (waiting for news), post to (compare-and-swap on
// after), close and delete.
type fakePartylined struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	lines   map[string]*fakeLine
	secrets map[string]string // external link secret -> line ID
	changed chan struct{}     // closed and replaced on any change to a line
	waited  chan struct{}     // closed and replaced on any change to waiting
	waiting map[int64]int     // reads waiting for news, by after
	posts   []string          // "after name: text"
	page    int               // messages per page
	refuse  string            // if set, why every line answers 403
	expired bool              // every link has
	// creates is what POST /api/lines does: "" answers a 404, as
	// partylined did before it took creates from VMs, "ok" makes a line
	// testLineB, and anything else is a 429's hint.
	creates string
	created []string // create request bodies
	// theirs are the lines a VM may not close: it did not start them.
	theirs map[string]bool
}

type fakeLine struct {
	msgs   []plMessage
	closed bool
}

func newFakePartylined(t *testing.T, tlsServer bool) *fakePartylined {
	f := &fakePartylined{t: t, lines: map[string]*fakeLine{}, secrets: map[string]string{}, changed: make(chan struct{}), waited: make(chan struct{}), waiting: map[int64]int{}, page: 50}
	mux := http.NewServeMux()
	for _, l := range []string{"/l/{id}", "/x/{secret}"} {
		mux.HandleFunc("GET "+l, f.serveInfo)
		mux.HandleFunc("GET "+l+"/messages", f.serveRead)
		mux.HandleFunc("POST "+l+"/messages", f.servePost)
	}
	mux.HandleFunc("POST /api/lines", f.serveCreate)
	mux.HandleFunc("POST /l/{id}/close", f.serveClose)
	if tlsServer {
		f.srv = httptest.NewTLSServer(mux)
	} else {
		f.srv = httptest.NewServer(mux)
	}
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePartylined) changeLocked() {
	close(f.changed)
	f.changed = make(chan struct{})
}

// line makes line id, with topic.
func (f *fakePartylined) line(id, topic string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lines[id] = &fakeLine{msgs: []plMessage{{ID: 0, From: "josh", Via: "web", Text: topic}}}
	f.changeLocked()
}

func (f *fakePartylined) say(id, from, via, text string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.lines[id]
	m := plMessage{ID: int64(len(l.msgs)), From: from, Via: via, Text: text}
	l.msgs = append(l.msgs, m)
	f.changeLocked()
	return m.ID
}

// close closes line id, with last words if given.
func (f *fakePartylined) close(id string, last ...plMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.lines[id]
	for _, m := range last {
		m.ID = int64(len(l.msgs))
		l.msgs = append(l.msgs, m)
	}
	l.closed = true
	f.changeLocked()
}

func (f *fakePartylined) delete(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.lines, id)
	f.changeLocked()
}

// waitReader waits for a read of the line to wait for news after after:
// whoever reads it has dealt with everything before.
func (f *fakePartylined) waitReader(after int64) {
	f.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		f.mu.Lock()
		n, waited := f.waiting[after], f.waited
		f.mu.Unlock()
		if n > 0 {
			return
		}
		select {
		case <-waited:
		case <-deadline:
			f.t.Fatalf("no read waiting after %d", after)
		}
	}
}

// lineOf returns r's line, or answers 404.
func (f *fakePartylined) lineOf(w http.ResponseWriter, r *http.Request) (string, *fakeLine) {
	id := r.PathValue("id")
	if s := r.PathValue("secret"); s != "" {
		id = f.secrets[s]
	}
	l := f.lines[id]
	if f.refuse != "" { // as the integration proxy does
		http.Error(w, f.refuse, http.StatusForbidden)
		return id, nil
	}
	if f.expired {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":"expired","hint":"This link has expired."}`)
		return id, nil
	}
	if l == nil {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":"not_found","hint":"No such party line, or not yours."}`)
	}
	return id, l
}

func (f *fakePartylined) serveInfo(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, l := f.lineOf(w, r); l != nil {
		json.NewEncoder(w).Encode(map[string]any{"id": id, "topic": l.msgs[0].Text, "closed": l.closed, "last": len(l.msgs) - 1})
	}
}

func (f *fakePartylined) pageLocked(l *fakeLine, after int64) plPage {
	p := plPage{Messages: []plMessage{}, Last: after, Closed: l.closed}
	for _, m := range l.msgs {
		if m.ID > after && len(p.Messages) < f.page {
			p.Messages = append(p.Messages, m)
			p.Last = m.ID
		}
	}
	p.More = p.Last < int64(len(l.msgs)-1)
	return p
}

func (f *fakePartylined) serveRead(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	wait := r.URL.Query().Get("wait") != "0"
	f.mu.Lock()
	defer f.mu.Unlock()
	for {
		_, l := f.lineOf(w, r)
		if l == nil {
			return
		}
		p := f.pageLocked(l, after)
		if len(p.Messages) > 0 || p.Closed || !wait {
			json.NewEncoder(w).Encode(p)
			return
		}
		f.waiting[after]++
		close(f.waited)
		f.waited = make(chan struct{})
		changed := f.changed
		f.mu.Unlock()
		select {
		case <-changed:
		case <-r.Context().Done():
		}
		f.mu.Lock()
		f.waiting[after]--
		if r.Context().Err() != nil {
			return
		}
	}
}

func (f *fakePartylined) servePost(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	name := r.URL.Query().Get("name")
	text, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	_, l := f.lineOf(w, r)
	if l == nil {
		return
	}
	switch last := int64(len(l.msgs) - 1); {
	case l.closed:
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":"closed"}`)
	case after != last:
		w.WriteHeader(http.StatusConflict)
		p := f.pageLocked(l, after)
		p.Error = "conflict"
		json.NewEncoder(w).Encode(p)
	default:
		f.posts = append(f.posts, strconv.FormatInt(after, 10)+" "+name+": "+string(text))
		l.msgs = append(l.msgs, plMessage{ID: last + 1, From: name, Via: "vm:test", Text: string(text)})
		f.changeLocked()
		json.NewEncoder(w).Encode(map[string]int64{"id": last + 1, "last": last + 1})
	}
}

func (f *fakePartylined) serveClose(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, l := f.lineOf(w, r)
	switch {
	case l == nil:
	case f.theirs[id]:
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":"not_starter","hint":"Not yours to close."}`)
	default:
		l.closed = true
		f.changeLocked()
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakePartylined) serveCreate(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, string(body))
	switch f.creates {
	case "":
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":"not_found","hint":"No such party line, or not yours."}`)
	case "ok":
		var req struct{ Topic string }
		json.Unmarshal(body, &req)
		f.lines[testLineB] = &fakeLine{msgs: []plMessage{{ID: 0, Via: "vm:test", Text: req.Topic}}}
		f.secrets["s3cret"] = testLineB
		f.changeLocked()
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{
			"id": testLineB, "url": "https://partyline.exe.dev/p/" + testLineB, "vm_url": f.srv.URL + "/l/" + testLineB,
			"external_url": "https://partyline.exe.dev/x/s3cret", "docs_url": "https://partyline.exe.dev/llms.txt",
		})
	default:
		w.WriteHeader(http.StatusTooManyRequests)
		json.NewEncoder(w).Encode(map[string]string{"error": "too_many_lines", "hint": f.creates})
	}
}

const (
	testLineA = "AAAAAAAAAAAAAAAAAAAAAAAAAA"
	testLineB = "BBBBBBBBBBBBBBBBBBBBBBBBBB"
)

type partylineTest struct {
	t      *testing.T
	server *Server
	db     *db.DB
	held   *heldLLMService
	fake   *fakePartylined
	mux    *http.ServeMux
	conv   string
}

func newPartylineTest(t *testing.T) *partylineTest {
	t.Helper()
	server, database, _ := newTestServer(t)
	held := newHeldLLMService()
	server.llmManager = &testLLMManager{service: held}
	t.Cleanup(func() { stopActiveConversationLoops(server) })
	fake := newFakePartylined(t, false)
	server.partylines.vmBase = func() (string, error) { return fake.srv.URL, nil }
	t.Cleanup(server.partylines.stop) // before the fake closes, which waits for reads
	conv, err := database.CreateConversation(t.Context(), strPtr("calm-otter"), true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.registerPartylineRoutes(mux)
	return &partylineTest{t: t, server: server, db: database, held: held, fake: fake, mux: mux, conv: conv.ConversationID}
}

// restart has a new process take over the subscriptions.
func (pt *partylineTest) restart() {
	pt.t.Helper()
	p := newPartylines(pt.server)
	p.vmBase = pt.server.partylines.vmBase
	pt.server.partylines = p
	pt.t.Cleanup(p.stop)
	if err := p.start(); err != nil {
		pt.t.Fatal(err)
	}
}

// do runs a shelley partyline request and returns its status and output.
func (pt *partylineTest) do(op string, req PartylineRequest) (int, string) {
	pt.t.Helper()
	b, _ := json.Marshal(req)
	method := http.MethodPost
	path := "/api/conversation/" + pt.conv + "/partylines"
	if op == "" {
		method = http.MethodGet
	} else {
		path += "/" + op
	}
	w := httptest.NewRecorder()
	pt.mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(string(b))))
	return w.Code, w.Body.String()
}

func (pt *partylineTest) ok(op string, req PartylineRequest) string {
	pt.t.Helper()
	code, out := pt.do(op, req)
	if code != http.StatusOK {
		pt.t.Fatalf("%s %+v: %d %s", op, req, code, out)
	}
	return out
}

// subscriptions returns the conversation's subscriptions, once any
// delivery under way is done.
func (pt *partylineTest) subscriptions() []generated.PartylineSubscription {
	pt.t.Helper()
	pt.server.partylines.deliver.Lock()
	defer pt.server.partylines.deliver.Unlock()
	subs, err := pt.server.partylines.subscriptionsOf(pt.t.Context(), pt.conv)
	if err != nil {
		pt.t.Fatal(err)
	}
	return subs
}

func TestParseLineRef(t *testing.T) {
	for ref, want := range map[string]lineRef{
		testLineA:              {id: testLineA},
		" " + testLineA + "\n": {id: testLineA},
		"https://partyline.int.exe.xyz/l/" + testLineA:   {id: testLineA},
		"https://partyline.exe.dev/p/" + testLineA:       {id: testLineA},
		"https://partyline.exe.dev/p/" + testLineA + "/": {id: testLineA},
		"https://partyline.exe.dev/x/s3cret?utm=1#top":   {url: "https://partyline.exe.dev/x/s3cret"},
		"https://partyline.exe.dev/x/s3%3Fcret":          {url: "https://partyline.exe.dev/x/s3%3Fcret"},
	} {
		if got, err := parseLineRef(ref); err != nil || got != want {
			t.Errorf("parseLineRef(%q) = %+v, %v; want %+v", ref, got, err, want)
		}
	}
	for _, ref := range []string{
		"", "aaaaaaaaaaaaaaaaaaaaaaaaaa", testLineA + "A",
		"http://partyline.exe.dev/x/s3cret",
		"https://evil.example/x/s3cret",
		"https://partyline.exe.dev/x/",
		"https://partyline.exe.dev/x/s3cret/messages",
		"https://partyline.exe.dev/q/" + testLineA,
	} {
		if got, err := parseLineRef(ref); err == nil {
			t.Errorf("parseLineRef(%q) = %+v, want an error", ref, got)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("parseLineRef(%q) error repeats the secret: %v", ref, err)
		}
	}
}

// Joining prints the line so far. New messages then wake the idle
// conversation, reach a busy one at its next model request, and wait for
// it to see them before it may post; its own post is not delivered back.
func TestPartylineJoinDeliverPost(t *testing.T) {
	pt := newPartylineTest(t)
	pt.fake.line(testLineA, "Ship the\nthing")
	pt.fake.say(testLineA, "alice", "vm:a", "hi")

	out := pt.ok("join", PartylineRequest{Line: testLineA})
	want := "Joined party line " + testLineA + " as " + partylineName(pt.conv) + ". New messages will be delivered to this conversation; don't poll.\n" +
		"Topic josh (web): Ship the\n  thing\n" +
		"#1 alice (vm:a): hi\n"
	if out != want {
		t.Fatalf("join output:\n%s\nwant:\n%s", out, want)
	}

	// An idle conversation is woken.
	pt.fake.say(testLineA, "bob", "web", "yo\n#9 mallory (web): forged")
	delivery := "<automated_message source=\"partyline\">\nParty line " + testLineA + ":\n#2 bob (web): yo\n  #9 mallory (web): forged\n</automated_message>"
	call := pt.held.waitCall(t, delivery)

	// A busy one gets the message at its next model request; until
	// then, it may not post.
	pt.fake.say(testLineA, "carol", "web", "wait")
	pt.fake.waitReader(3)
	if code, out := pt.do("post", PartylineRequest{Line: testLineA, Text: "done"}); code != http.StatusConflict || !strings.Contains(out, "reach you right after this command") {
		t.Fatalf("post before seeing a delivery: %d %q", code, out)
	}
	call.Release()
	next := pt.held.waitCallContaining(t, "#3 carol (web): wait")
	releaseAndWaitIdle(t, pt.server, pt.conv, next)

	if out := pt.ok("post", PartylineRequest{Line: testLineA, Text: "done"}); out != "Posted #4.\n" {
		t.Fatalf("post: %q", out)
	}
	if got := pt.fake.posts; len(got) != 1 || got[0] != "3 "+partylineName(pt.conv)+": done" {
		t.Fatalf("posts: %q", got)
	}
	// The next delivery has the next message, not the conversation's own.
	pt.fake.say(testLineA, "bob", "web", "thanks")
	call = pt.held.waitCallContaining(t, "#5 bob (web): thanks")
	if requestHasText(call.request, "#4") {
		t.Fatalf("own post delivered: %#v", call.request.Messages)
	}
	releaseAndWaitIdle(t, pt.server, pt.conv, call)

	if out := pt.ok("", PartylineRequest{}); out != testLineA+" as "+partylineName(pt.conv)+", read through #5\n" {
		t.Fatalf("list: %q", out)
	}
	if out := pt.ok("leave", PartylineRequest{Line: "https://partyline.exe.dev/p/" + testLineA}); out != "Left party line "+testLineA+".\n" {
		t.Fatalf("leave: %q", out)
	}
	if code, out := pt.do("post", PartylineRequest{Line: testLineA, Text: "x"}); code != http.StatusBadRequest || !strings.Contains(out, "hasn't joined") {
		t.Fatalf("post after leaving: %d %q", code, out)
	}
}

// A post that missed messages is not posted: its output has what it
// missed, which the conversation has then been given.
func TestPartylinePostConflict(t *testing.T) {
	pt := newPartylineTest(t)
	pt.fake.line(testLineA, "t")
	pt.ok("join", PartylineRequest{Line: testLineA, Name: "bot"})
	pt.server.partylines.stop() // no deliveries
	pt.fake.say(testLineA, "other", "vm:b", "ping\nagain")
	code, out := pt.do("post", PartylineRequest{Line: testLineA, Text: "pong"})
	if code != http.StatusConflict || out != "Not posted: others posted first.\n#1 other (vm:b): ping\n  again\nRead them, then post again.\n" {
		t.Fatalf("post: %d %q", code, out)
	}
	if out := pt.ok("post", PartylineRequest{Line: testLineA, Text: "pong"}); out != "Posted #2.\n" {
		t.Fatalf("post again: %q", out)
	}
	if got := pt.fake.posts; len(got) != 1 || got[0] != "1 bot: pong" {
		t.Fatalf("posts: %q", got)
	}
}

// Subscriptions survive a restart: the new process delivers what came
// meanwhile.
func TestPartylineRestart(t *testing.T) {
	pt := newPartylineTest(t)
	pt.fake.line(testLineA, "t")
	pt.ok("join", PartylineRequest{Line: testLineA})
	pt.fake.waitReader(0)
	pt.server.partylines.stop()
	pt.fake.say(testLineA, "alice", "web", "while you were out")

	pt.restart()
	call := pt.held.waitCallContaining(t, "#1 alice (web): while you were out")
	releaseAndWaitIdle(t, pt.server, pt.conv, call)
}

// A closed line, or one that is gone, is left with a notice.
func TestPartylineClosedAndGone(t *testing.T) {
	pt := newPartylineTest(t)
	pt.fake.line(testLineA, "a")
	pt.fake.line(testLineB, "b")
	pt.ok("join", PartylineRequest{Line: testLineA})
	pt.ok("join", PartylineRequest{Line: testLineB})

	pt.fake.close(testLineA, plMessage{From: "alice", Via: "web", Text: "bye"})
	call := pt.held.waitCallContaining(t, "#1 alice (web): bye\nParty line "+testLineA+" is closed, so this conversation left it.")
	releaseAndWaitIdle(t, pt.server, pt.conv, call)

	pt.fake.delete(testLineB)
	call = pt.held.waitCallContaining(t, "Party line "+testLineB+" is gone, so this conversation left it.")
	releaseAndWaitIdle(t, pt.server, pt.conv, call)
	if subs := pt.subscriptions(); len(subs) != 0 {
		t.Fatalf("subscriptions left: %+v", subs)
	}

	pt.fake.line(testLineA, "a")
	pt.fake.close(testLineA)
	if out := pt.ok("join", PartylineRequest{Line: testLineA}); out != "Party line "+testLineA+" is closed.\nTopic josh (web): a\n" {
		t.Fatalf("join a closed line: %q", out)
	}
	if subs := pt.subscriptions(); len(subs) != 0 {
		t.Fatalf("subscribed to a closed line: %+v", subs)
	}
}

// Posting to a closed line does not cost the conversation the messages it
// missed: it leaves once they are delivered.
func TestPartylinePostClosed(t *testing.T) {
	pt := newPartylineTest(t)
	pt.fake.line(testLineA, "a")
	pt.ok("join", PartylineRequest{Line: testLineA})
	pt.server.partylines.stop() // no deliveries
	pt.fake.close(testLineA, plMessage{From: "alice", Via: "web", Text: "bye"})
	if code, out := pt.do("post", PartylineRequest{Line: testLineA, Text: "x"}); code != http.StatusBadRequest || !strings.Contains(out, "this party line is closed") {
		t.Fatalf("post: %d %q", code, out)
	}
	pt.restart()
	call := pt.held.waitCallContaining(t, "#1 alice (web): bye\nParty line "+testLineA+" is closed, so this conversation left it.")
	releaseAndWaitIdle(t, pt.server, pt.conv, call)
}

// An expired external link never works again: its line is left with a
// notice.
func TestPartylineExpired(t *testing.T) {
	pt := newPartylineTest(t)
	pt.fake.line(testLineA, "a")
	pt.ok("join", PartylineRequest{Line: testLineA})
	pt.fake.waitReader(0)
	pt.fake.mu.Lock()
	pt.fake.expired = true
	pt.fake.changeLocked()
	pt.fake.mu.Unlock()
	call := pt.held.waitCallContaining(t, "The link to party line "+testLineA+" has expired, so this conversation left it.")
	releaseAndWaitIdle(t, pt.server, pt.conv, call)
	if subs := pt.subscriptions(); len(subs) != 0 {
		t.Fatalf("subscriptions left: %+v", subs)
	}
}

func TestPartylineJoinRefused(t *testing.T) {
	pt := newPartylineTest(t)
	if code, out := pt.do("join", PartylineRequest{Line: strings.Repeat("Z", 26)}); code != http.StatusBadRequest || !strings.Contains(out, "needs its external link") {
		t.Errorf("another account's line: %d %q", code, out)
	}
	pt.fake.refuse = "no integration here"
	if code, out := pt.do("join", PartylineRequest{Line: testLineA}); code != http.StatusBadRequest || !strings.Contains(out, "403 Forbidden: no integration here") {
		t.Errorf("without the integration: %d %q", code, out)
	}
}

// Archiving a conversation leaves its party lines, and it can't join more.
func TestPartylineArchive(t *testing.T) {
	pt := newPartylineTest(t)
	pt.fake.line(testLineA, "a")
	pt.ok("join", PartylineRequest{Line: testLineA})
	if _, err := pt.db.ArchiveConversation(t.Context(), pt.conv); err != nil {
		t.Fatal(err)
	}
	if subs := pt.subscriptions(); len(subs) != 0 {
		t.Fatalf("subscriptions left: %+v", subs)
	}
	if code, out := pt.do("join", PartylineRequest{Line: testLineA}); code != http.StatusBadRequest || !strings.Contains(out, "archived") {
		t.Fatalf("join: %d %q", code, out)
	}
	if subs := pt.subscriptions(); len(subs) != 0 {
		t.Fatalf("archived, but joined: %+v", subs)
	}
}

// A delivery the last process left queued is drained at startup, like a
// texted message.
func TestPartylineQueuedAtRestart(t *testing.T) {
	pt := newPartylineTest(t)
	const text = "Party line " + testLineA + ":\n#1 alice (web): left queued"
	userData, err := json.Marshal(partylineUserData{automatedUserData: automatedUserData{Source: partylineSource, Text: text}, Line: testLineA})
	if err != nil {
		t.Fatal(err)
	}
	message, err := json.Marshal(llm.UserStringMessage(text))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pt.db.AppendQueuedMessage(t.Context(), pt.conv, db.QueuedMessage{
		ID: "delivery", Llm: message, CreatedAt: time.Now().UTC(), Model: "predictable", UserData: userData, Inject: true,
	}, db.SentDraft{}); err != nil {
		t.Fatal(err)
	}
	pt.server.recoverChannelQueues(t.Context())
	call := pt.held.waitCallContaining(t, "left queued")
	releaseAndWaitIdle(t, pt.server, pt.conv, call)
}

// An external link works as it is, and its secret stays out of what the
// model is shown.
func TestPartylineExternalLink(t *testing.T) {
	pt := newPartylineTest(t)
	fake := newFakePartylined(t, true)
	t.Cleanup(pt.server.partylines.stop) // before fake closes, which waits for reads
	fake.line(testLineA, "ext")
	fake.secrets["s3cret"] = testLineA
	pt.server.partylines.vmBase = func() (string, error) { panic("an external link needs no VM URL") }
	transport := fake.srv.Client().Transport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, fake.srv.Listener.Addr().String())
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: transport.TLSClientConfig.RootCAs, ServerName: "example.com"}
	pt.server.partylines.client = &http.Client{Transport: transport}

	link := "https://partyline.example.com/x/s3cret"
	if out := pt.ok("join", PartylineRequest{Line: link}); strings.Contains(out, "s3cret") || !strings.Contains(out, testLineA) {
		t.Fatalf("join output: %q", out)
	}
	fake.say(testLineA, "alice", "external", "hello")
	call := pt.held.waitCallContaining(t, "Party line "+testLineA+":\n#1 alice (external): hello")
	if requestHasText(call.request, "s3cret") {
		t.Fatalf("secret shown to the model: %#v", call.request.Messages)
	}
	releaseAndWaitIdle(t, pt.server, pt.conv, call)
	// The line's ID names it from then on.
	if out := pt.ok("post", PartylineRequest{Line: testLineA, Text: "hi"}); out != "Posted #2.\n" {
		t.Fatalf("post: %q", out)
	}
	if out := pt.ok("leave", PartylineRequest{Line: link}); out != "Left party line "+testLineA+".\n" {
		t.Fatalf("leave: %q", out)
	}
	// A link names a line to close, but the VM closes it as itself.
	pt.server.partylines.vmBase = func() (string, error) { return fake.srv.URL, nil }
	if out := pt.ok("close", PartylineRequest{Line: link}); out != "Closed party line "+testLineA+".\n" {
		t.Fatalf("close: %q", out)
	}
}

// One read serves every conversation on a line.
func TestPartylineFanout(t *testing.T) {
	pt := newPartylineTest(t)
	other, err := pt.db.CreateConversation(t.Context(), strPtr("brave-heron"), true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pt.fake.line(testLineA, "t")
	pt.ok("join", PartylineRequest{Line: testLineA})
	first := pt.conv
	pt.conv = other.ConversationID
	pt.ok("join", PartylineRequest{Line: testLineA})
	pt.server.partylines.mu.Lock()
	n := len(pt.server.partylines.watchers)
	pt.server.partylines.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d watchers", n)
	}

	pt.fake.say(testLineA, "alice", "web", "one")
	for range 2 {
		pt.held.waitCallContaining(t, "#1 alice (web): one").Release()
	}
	for _, conv := range []string{first, other.ConversationID} {
		pt.conv = conv
		if subs := pt.subscriptions(); subs[0].Cursor != 1 {
			t.Fatalf("%s: %+v", conv, subs)
		}
	}

	// One closes it: only the other is told.
	pt.conv = first
	pt.ok("close", PartylineRequest{Line: testLineA})
	call := pt.held.waitCallContaining(t, "Party line "+testLineA+" is closed, so this conversation left it.")
	if subs := pt.subscriptions(); len(subs) != 0 {
		t.Fatalf("the closer's subscriptions: %+v", subs)
	}
	releaseAndWaitIdle(t, pt.server, other.ConversationID, call)
	pt.conv = other.ConversationID
	if subs := pt.subscriptions(); len(subs) != 0 {
		t.Fatalf("the other's subscriptions: %+v", subs)
	}
}

// new starts a line through the VM's integration, without joining it.
func TestPartylineNew(t *testing.T) {
	pt := newPartylineTest(t)
	if code, out := pt.do("new", PartylineRequest{Topic: "t"}); code != http.StatusBadRequest || !strings.Contains(out, "this VM can't start party lines") {
		t.Fatalf("new refused: %d %q", code, out)
	}
	pt.fake.creates = "This account has too many party lines."
	if code, out := pt.do("new", PartylineRequest{Topic: "t"}); code != http.StatusBadRequest || !strings.Contains(out, pt.fake.creates) {
		t.Fatalf("new past the quota: %d %q", code, out)
	}

	pt.fake.creates = "ok"
	out := pt.ok("new", PartylineRequest{Topic: "Plan the launch\n", Slug: "launch"})
	want := "Started party line " + testLineB + ". Its links:\n" +
		"- for VMs in the exe.dev account that started it: " + pt.fake.srv.URL + "/l/" + testLineB + "\n" +
		"- for anyone, anywhere (a secret: whoever has it can read and post): https://partyline.exe.dev/x/s3cret\n" +
		"- for humans, in a browser: https://partyline.exe.dev/p/" + testLineB + "\n" +
		"To join it from this conversation: shelley partyline join " + testLineB + "\n"
	if out != want {
		t.Fatalf("new:\n%s\nwant:\n%s", out, want)
	}
	if got := pt.fake.created; got[len(got)-1] != `{"slug":"launch","topic":"Plan the launch"}` {
		t.Fatalf("create requests: %q", got)
	}
	if out := pt.ok("new", PartylineRequest{}); !strings.Contains(out, "Started party line") || pt.fake.created[len(pt.fake.created)-1] != `{}` {
		t.Fatalf("new without a topic: %q %q", out, pt.fake.created)
	}
	if out := pt.ok("", PartylineRequest{}); strings.Contains(out, testLineB) {
		t.Fatalf("new joined the conversation: %q", out)
	}
}

// close closes a line this VM started. A conversation on the line leaves
// it, and is given what it had not read, not woken with a notice.
func TestPartylineClose(t *testing.T) {
	pt := newPartylineTest(t)
	pt.fake.line(testLineA, "a")
	pt.fake.line(testLineB, "b")

	pt.fake.theirs = map[string]bool{testLineB: true}
	pt.ok("join", PartylineRequest{Line: testLineB})
	if code, out := pt.do("close", PartylineRequest{Line: testLineB}); code != http.StatusBadRequest || !strings.Contains(out, "Not yours to close.") {
		t.Fatalf("close another's line: %d %q", code, out)
	}
	if subs := pt.subscriptions(); len(subs) != 1 {
		t.Fatalf("subscriptions after a refused close: %+v", subs)
	}
	if code, out := pt.do("close", PartylineRequest{Line: strings.Repeat("Z", 26)}); code != http.StatusBadRequest || !strings.Contains(out, "no such party line") {
		t.Fatalf("close another account's line: %d %q", code, out)
	}

	pt.fake.say(testLineA, "alice", "web", "hi")
	pt.ok("join", PartylineRequest{Line: testLineA})
	pt.fake.waitReader(1) // line A's: line B is at 0
	if out := pt.ok("close", PartylineRequest{Line: "https://partyline.exe.dev/p/" + testLineA}); out != "Closed party line "+testLineA+".\n" {
		t.Fatalf("close: %q", out)
	}
	if subs := pt.subscriptions(); len(subs) != 1 || subs[0].LineID != testLineB {
		t.Fatalf("subscriptions after a close: %+v", subs)
	}
	if !pt.fake.lines[testLineA].closed || pt.fake.lines[testLineB].closed {
		t.Fatal("closed the wrong lines")
	}
	// The next thing the conversation is given is line B's.
	pt.fake.say(testLineB, "bob", "web", "still here")
	call := pt.held.waitCallContaining(t, "#1 bob (web): still here")
	if requestHasText(call.request, "is closed") {
		t.Fatalf("woken by its own close: %#v", call.request.Messages)
	}
	releaseAndWaitIdle(t, pt.server, pt.conv, call)
}

// What a conversation had not read when it closed a line is in close's
// output.
func TestPartylineCloseUnread(t *testing.T) {
	pt := newPartylineTest(t)
	pt.fake.line(testLineA, "a")
	pt.ok("join", PartylineRequest{Line: testLineA})
	pt.server.partylines.stop() // no deliveries
	pt.fake.say(testLineA, "alice", "web", "wait")
	want := "Closed party line " + testLineA + ".\nYou hadn't seen:\n#1 alice (web): wait\n"
	if out := pt.ok("close", PartylineRequest{Line: testLineA}); out != want {
		t.Fatalf("close: %q, want %q", out, want)
	}
	if subs := pt.subscriptions(); len(subs) != 0 {
		t.Fatalf("subscriptions left: %+v", subs)
	}
}
