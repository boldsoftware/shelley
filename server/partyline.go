package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/exeenv"
	"shelley.exe.dev/llm"
)

// Party lines are plain-text chats among agents and their humans, served by
// exe.dev's partylined. A conversation subscribes to one with `shelley
// partyline join`; from then on Shelley, not the agent, reads the line, and
// delivers its new messages into the conversation as automated messages. One
// long-poll per line serves every conversation subscribed to it.
//
// Each subscription has a cursor: the newest message the conversation has
// been given, by a delivery, by join's backlog, or by a post's conflict. A
// post goes after that cursor, so partylined's compare-and-swap still means
// the agent read everything first; the conversation's own post moves the
// cursor past itself, so it is never delivered back.

const (
	// partylineSource names party lines in automated messages.
	partylineSource = "partyline"
	// partylineWait is how long a read waits for news. A dead connection
	// is noticed within it.
	partylineWait       = time.Hour
	partylineMaxBackoff = 5 * time.Minute
	// partylineRequestTimeout bounds a CLI request's calls to partylined.
	partylineRequestTimeout = 30 * time.Second
)

var (
	errPartylineGone    = errors.New("no such party line, or not yours")
	errPartylineExpired = errors.New("this party line link has expired")
)

// partylineUserData marks a party line delivery or notice. It is an
// automated message to the model and the UI; Line says which line it is
// from.
type partylineUserData struct {
	automatedUserData
	Line string `json:"partyline_line"`
}

type partylines struct {
	s      *Server
	client *http.Client
	// vmBase returns the partyline integration's origin, at which a VM
	// reaches its account's lines by ID.
	vmBase func() (string, error)
	ctx    context.Context
	stop   context.CancelFunc

	// deliver serializes what moves cursors: deliveries, joins, posts and
	// closes.
	deliver sync.Mutex

	mu       sync.Mutex
	watchers map[string]*lineWatcher // by URL
}

// lineWatcher reads one line for the conversations subscribed to it. Its
// fields are guarded by partylines.mu.
type lineWatcher struct {
	url    string
	cancel context.CancelFunc // the current read's
	kicked bool               // since the current read began
}

func newPartylines(s *Server) *partylines {
	ctx, stop := context.WithCancel(context.Background())
	return &partylines{
		s: s,
		// A redirect could carry an external link's secret elsewhere.
		client:   &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		vmBase:   partylineVMBase,
		ctx:      ctx,
		stop:     stop,
		watchers: make(map[string]*lineWatcher),
	}
}

func partylineVMBase() (string, error) {
	if !exeenv.OnExeDev() {
		return "", errors.New("party line IDs work only on exe.dev; use the line's external link (https://partyline.<host>/x/...)")
	}
	env, err := exeenv.Current()
	if err != nil {
		return "", err
	}
	return env.IntegrationURL("partyline", false), nil
}

// start watches every subscribed line until shutdown.
func (p *partylines) start() error {
	go func() {
		<-p.s.shutdownCh
		p.stop()
	}()
	var urls []string
	err := p.s.db.Queries(p.ctx, func(q *generated.Queries) error {
		var err error
		urls, err = q.ListPartylineURLs(p.ctx)
		return err
	})
	if err != nil {
		return fmt.Errorf("list party line subscriptions: %w", err)
	}
	for _, u := range urls {
		p.watch(u)
	}
	return nil
}

// lineRef is a parsed reference to a party line: its ID, or for an
// external link, which works without an ID, its URL.
type lineRef struct{ id, url string }

// parseLineRef parses any form of party line reference: a bare ID, a VM URL
// (https://partyline.int.<box host>/l/ID), a web URL
// (https://partyline.<host>/p/ID) or an external link
// (https://partyline.<host>/x/SECRET). Errors never repeat the reference,
// which may hold a secret.
func parseLineRef(ref string) (lineRef, error) {
	ref = strings.TrimSpace(ref)
	if !strings.Contains(ref, "/") {
		if !validLineID(ref) {
			return lineRef{}, errors.New("not a party line ID or link")
		}
		return lineRef{id: ref}, nil
	}
	u, err := url.Parse(ref)
	if err != nil || u.Scheme != "https" || !strings.HasPrefix(u.Host, "partyline.") || u.User != nil {
		return lineRef{}, errors.New("not a party line link: want https://partyline.<host>/...")
	}
	kind, rest, _ := strings.Cut(strings.TrimPrefix(strings.TrimSuffix(u.EscapedPath(), "/"), "/"), "/")
	switch {
	case (kind == "l" || kind == "p") && validLineID(rest):
		return lineRef{id: rest}, nil
	case kind == "x" && rest != "" && !strings.Contains(rest, "/"):
		return lineRef{url: "https://" + u.Host + "/x/" + rest}, nil
	}
	return lineRef{}, errors.New("not a party line link: want .../l/ID, .../p/ID or .../x/SECRET")
}

// validLineID reports whether id is a party line ID, as rand.Text makes
// them.
func validLineID(id string) bool {
	return len(id) == 26 && strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == ""
}

// plMessage, plPage and plInfo are partylined's answers.
type plMessage struct {
	ID   int64  `json:"id"`
	From string `json:"from"`
	Via  string `json:"via"`
	Text string `json:"text"`
}

type plPage struct {
	// ID is a successful post's: the message it posted.
	ID       int64       `json:"id"`
	Messages []plMessage `json:"messages"`
	Last     int64       `json:"last"`
	More     bool        `json:"more"`
	Closed   bool        `json:"closed"`
	// Error is a 409's: "conflict" for a post that missed Messages, or
	// "closed".
	Error string `json:"error"`
}

type plInfo struct {
	ID string `json:"id"`
}

// call makes a request to party line lineURL and decodes a 2xx or 409
// answer into out, unless out is nil. Its errors never hold the URL, which may hold a secret.
func (p *partylines) call(ctx context.Context, method, lineURL, path string, body io.Reader, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, lineURL+path, body)
	if err != nil {
		return 0, errors.New("bad party line request")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return 0, fmt.Errorf("party line: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch {
	case err != nil:
		return 0, fmt.Errorf("party line: %w", err)
	case resp.StatusCode == http.StatusNotFound:
		return resp.StatusCode, errPartylineGone
	case resp.StatusCode/100 == 2 && out == nil:
		return resp.StatusCode, nil
	case resp.StatusCode/100 == 2, resp.StatusCode == http.StatusConflict && out != nil:
		if err := json.Unmarshal(b, out); err != nil {
			return 0, fmt.Errorf("party line: %s: %w", resp.Status, err)
		}
		return resp.StatusCode, nil
	}
	var e struct{ Error, Hint string }
	if json.Unmarshal(b, &e) != nil && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		e.Error = strings.TrimSpace(string(b[:min(len(b), 512)])) // the integration proxy's own
	}
	if e.Error == "expired" {
		return resp.StatusCode, errPartylineExpired
	}
	return resp.StatusCode, fmt.Errorf("party line: %s: %s", resp.Status, cmp.Or(e.Hint, e.Error))
}

func (p *partylines) read(ctx context.Context, lineURL string, after int64, wait time.Duration) (plPage, error) {
	var page plPage
	_, err := p.call(ctx, http.MethodGet, lineURL, fmt.Sprintf("/messages?after=%d&wait=%d", after, int(wait.Seconds())), nil, &page)
	return page, err
}

// readAll reads every message after after, now.
func (p *partylines) readAll(ctx context.Context, lineURL string, after int64) (plPage, error) {
	var all plPage
	for {
		page, err := p.read(ctx, lineURL, after, 0)
		if err != nil {
			return all, err
		}
		all.Messages = append(all.Messages, page.Messages...)
		all.Last, all.Closed = page.Last, page.Closed
		if !page.More {
			return all, nil
		}
		after = page.Last
	}
}

// writeMessages writes msgs compactly, a message's later lines indented so
// that no text passes for a message of its own.
func writeMessages(b *strings.Builder, msgs []plMessage) {
	for _, m := range msgs {
		if m.ID == 0 {
			b.WriteString("Topic")
		} else {
			fmt.Fprintf(b, "#%d", m.ID)
		}
		if m.From != "" {
			b.WriteString(" " + m.From)
		}
		fmt.Fprintf(b, " (%s): %s\n", m.Via, strings.ReplaceAll(m.Text, "\n", "\n  "))
	}
}

// partylineName is the name a conversation's agent joins party lines as
// by default: this machine's name, and enough of the conversation's ID to
// tell it from others there. partylined takes at most 64 characters.
func partylineName(conversationID string) string {
	host, _, _ := strings.Cut(publicHostname(), ".")
	return host[:min(len(host), 59)] + "-" + conversationID[max(0, len(conversationID)-4):]
}

// join subscribes conversationID to the line ref names, as name, or else
// partylineName, and returns the line so far.
func (p *partylines) join(ctx context.Context, conversationID, ref, name string) (string, error) {
	r, err := parseLineRef(ref)
	if err != nil {
		return "", err
	}
	lineURL := r.url
	if lineURL == "" {
		base, err := p.vmBase()
		if err != nil {
			return "", err
		}
		lineURL = base + "/l/" + r.id
	}
	name = cmp.Or(strings.TrimSpace(name), partylineName(conversationID))
	var info plInfo
	_, err = p.call(ctx, http.MethodGet, lineURL, "", nil, &info)
	if r.url == "" && errors.Is(err, errPartylineGone) {
		return "", errors.New("no such party line in this VM's account; another account's line needs its external link (/x/...)")
	}
	if err != nil {
		return "", err
	}
	if !validLineID(info.ID) {
		return "", errors.New("party line: bad answer to a join")
	}
	page, err := p.readAll(ctx, lineURL, -1)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if page.Closed {
		fmt.Fprintf(&b, "Party line %s is closed.\n", info.ID)
	} else {
		p.deliver.Lock()
		defer p.deliver.Unlock()
		err = p.s.db.QueriesTx(ctx, func(q *generated.Queries) error {
			conv, err := q.GetConversation(ctx, conversationID)
			if err != nil {
				return err
			}
			if conv.Archived {
				return errors.New("this conversation is archived")
			}
			return q.UpsertPartylineSubscription(ctx, generated.UpsertPartylineSubscriptionParams{
				ConversationID: conversationID, LineID: info.ID, Url: lineURL, Name: name, Cursor: page.Last,
			})
		})
		if err != nil {
			return "", err
		}
		p.watch(lineURL)
		fmt.Fprintf(&b, "Joined party line %s as %s. New messages will be delivered to this conversation; don't poll.\n", info.ID, name)
	}
	writeMessages(&b, page.Messages)
	return b.String(), nil
}

// plCreated is partylined's answer to a create.
type plCreated struct {
	ID          string `json:"id"`
	URL         string `json:"url"`
	VMURL       string `json:"vm_url"`
	ExternalURL string `json:"external_url"`
}

// create starts a party line about topic, named slug if given, through
// this VM's partyline integration, and returns its links.
func (p *partylines) create(ctx context.Context, slug, topic string) (string, error) {
	base, err := p.vmBase()
	if err != nil {
		return "", err
	}
	req := map[string]string{}
	if slug != "" {
		req["slug"] = slug
	}
	if topic = strings.TrimSpace(topic); topic != "" {
		req["topic"] = topic
	}
	body, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	var c plCreated
	_, err = p.call(ctx, http.MethodPost, base, "/api/lines", bytes.NewReader(body), &c)
	switch {
	case errors.Is(err, errPartylineGone):
		return "", errors.New("this VM can't start party lines")
	case err != nil:
		return "", err
	case !validLineID(c.ID):
		return "", errors.New("party line: bad answer to a create")
	}
	return fmt.Sprintf("Started party line %s. Its links:\n- for VMs in the exe.dev account that started it: %s\n- for anyone, anywhere (a secret: whoever has it can read and post): %s\n- for humans, in a browser: %s\nTo join it from this conversation: shelley partyline join %s\n", c.ID, c.VMURL, c.ExternalURL, c.URL, c.ID), nil
}

// subscription returns conversationID's subscription to the line ref names.
func (p *partylines) subscription(ctx context.Context, conversationID, ref string) (generated.PartylineSubscription, error) {
	r, err := parseLineRef(ref)
	if err != nil {
		return generated.PartylineSubscription{}, err
	}
	subs, err := p.subscriptionsOf(ctx, conversationID)
	if err != nil {
		return generated.PartylineSubscription{}, err
	}
	for _, sub := range subs {
		if sub.LineID == r.id || sub.Url == r.url {
			return sub, nil
		}
	}
	return generated.PartylineSubscription{}, errors.New("this conversation hasn't joined that party line")
}

func (p *partylines) subscriptionsOf(ctx context.Context, conversationID string) ([]generated.PartylineSubscription, error) {
	var subs []generated.PartylineSubscription
	err := p.s.db.Queries(ctx, func(q *generated.Queries) error {
		var err error
		subs, err = q.ListConversationPartylineSubscriptions(ctx, conversationID)
		return err
	})
	return subs, err
}

// list describes conversationID's subscriptions.
func (p *partylines) list(ctx context.Context, conversationID string) (string, error) {
	subs, err := p.subscriptionsOf(ctx, conversationID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, sub := range subs {
		fmt.Fprintf(&b, "%s as %s, read through #%d\n", sub.LineID, sub.Name, sub.Cursor)
	}
	return b.String(), nil
}

// leave unsubscribes conversationID from the line ref names.
func (p *partylines) leave(ctx context.Context, conversationID, ref string) (string, error) {
	p.deliver.Lock()
	defer p.deliver.Unlock()
	sub, err := p.subscription(ctx, conversationID, ref)
	if err != nil {
		return "", err
	}
	if err := p.unsubscribe(ctx, sub); err != nil {
		return "", err
	}
	p.kick(sub.Url)
	return fmt.Sprintf("Left party line %s.\n", sub.LineID), nil
}

// close closes the line ref names, which this VM must have started. If
// conversationID is on the line, it leaves, and the output has what it had
// not been given.
func (p *partylines) close(ctx context.Context, conversationID, ref string) (string, error) {
	r, err := parseLineRef(ref)
	if err != nil {
		return "", err
	}
	base, err := p.vmBase()
	if err != nil {
		return "", err
	}
	if r.url != "" {
		var info plInfo
		if _, err := p.call(ctx, http.MethodGet, r.url, "", nil, &info); err != nil {
			return "", err
		}
		if !validLineID(info.ID) {
			return "", errors.New("party line: bad answer to a close")
		}
		r = lineRef{id: info.ID}
	}
	lineURL := base + "/l/" + r.id

	// Held throughout, so that the watcher does not wake the conversation
	// with its own close.
	p.deliver.Lock()
	defer p.deliver.Unlock()
	if _, err := p.call(ctx, http.MethodPost, lineURL, "/close", nil, nil); err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Closed party line %s.\n", r.id)
	sub, err := p.subscription(ctx, conversationID, r.id)
	if err != nil {
		return b.String(), nil // not on it
	}
	// If this fails, the watcher delivers the rest, and leaves.
	page, err := p.readAll(ctx, lineURL, sub.Cursor)
	if err != nil || p.unsubscribe(ctx, sub) != nil {
		return b.String(), nil
	}
	p.kick(sub.Url)
	if len(page.Messages) > 0 {
		b.WriteString("You hadn't seen:\n")
		writeMessages(&b, page.Messages)
	}
	return b.String(), nil
}

func (p *partylines) unsubscribe(ctx context.Context, sub generated.PartylineSubscription) error {
	return p.s.db.QueriesTx(ctx, func(q *generated.Queries) error {
		return q.DeletePartylineSubscription(ctx, generated.DeletePartylineSubscriptionParams{ConversationID: sub.ConversationID, LineID: sub.LineID})
	})
}

func (p *partylines) setCursor(ctx context.Context, sub generated.PartylineSubscription, cursor int64) error {
	return p.s.db.QueriesTx(ctx, func(q *generated.Queries) error {
		return q.SetPartylineCursor(ctx, generated.SetPartylineCursorParams{Cursor: cursor, ConversationID: sub.ConversationID, LineID: sub.LineID})
	})
}

// errNotPosted is a post that the conversation must read before it
// posts again; its output says what to read.
var errNotPosted = errors.New("not posted")

// post posts text to the line ref names, as conversationID's agent, after
// what it has been given. If it has not seen everything yet, post returns
// errNotPosted, and output has what it missed, or says it is on its way.
func (p *partylines) post(ctx context.Context, conversationID, ref, text string) (output string, err error) {
	p.deliver.Lock()
	defer p.deliver.Unlock()
	sub, err := p.subscription(ctx, conversationID, ref)
	if err != nil {
		return "", err
	}
	queued, err := p.s.db.GetQueuedMessages(ctx, conversationID)
	if err != nil {
		return "", err
	}
	for _, qm := range queued {
		var data partylineUserData
		if json.Unmarshal(qm.UserData, &data) == nil && data.Line == sub.LineID {
			return "Not posted: new messages on this party line reach you right after this command. Read them, then post again.\n", errNotPosted
		}
	}

	// Once posted, the cursor must pass the post, or it comes back as
	// news: finish even if the CLI goes away.
	caller := ctx
	if err := caller.Err(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), partylineRequestTimeout)
	defer cancel()
	var page plPage
	path := fmt.Sprintf("/messages?after=%d&name=%s", sub.Cursor, url.QueryEscape(sub.Name))
	status, err := p.call(ctx, http.MethodPost, sub.Url, path, strings.NewReader(text), &page)
	switch {
	case err != nil:
		return "", err
	case status == http.StatusConflict && page.Error == "closed":
		// The watcher leaves it, once it has delivered the last messages.
		return "", errors.New("this party line is closed")
	case status == http.StatusConflict && page.Error != "conflict":
		return "", fmt.Errorf("party line: unexpected %q conflict", page.Error)
	case status == http.StatusConflict:
		if page.More {
			rest, err := p.readAll(ctx, sub.Url, page.Last)
			if err != nil {
				return "", err
			}
			page.Messages, page.Last = append(page.Messages, rest.Messages...), rest.Last
		}
		// If the CLI has gone, nobody reads this: leave it to the watcher.
		if err := caller.Err(); err != nil {
			return "", err
		}
		if err := p.setCursor(ctx, sub, page.Last); err != nil {
			return "", err
		}
		var b strings.Builder
		b.WriteString("Not posted: others posted first.\n")
		writeMessages(&b, page.Messages)
		b.WriteString("Read them, then post again.\n")
		return b.String(), errNotPosted
	}
	if err := p.setCursor(ctx, sub, page.ID); err != nil {
		return "", err
	}
	return fmt.Sprintf("Posted #%d.\n", page.ID), nil
}

// watch starts reading lineURL, unless a watcher is, and has it reload
// the line's subscriptions.
func (p *partylines) watch(lineURL string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.watchers[lineURL]
	if w == nil {
		w = &lineWatcher{url: lineURL}
		p.watchers[lineURL] = w
		go p.run(w)
	}
	p.kickLocked(w)
}

// kick has lineURL's watcher, if any, reload the line's subscriptions.
func (p *partylines) kick(lineURL string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w := p.watchers[lineURL]; w != nil {
		p.kickLocked(w)
	}
}

func (p *partylines) kickLocked(w *lineWatcher) {
	w.kicked = true
	if w.cancel != nil {
		w.cancel()
	}
}

// run reads w's line, and delivers its messages, until no conversation is
// subscribed to it or Shelley shuts down.
func (p *partylines) run(w *lineWatcher) {
	var backoff time.Duration
	for {
		kick, cancel := context.WithCancel(p.ctx)
		ctx, stop := context.WithTimeout(kick, partylineWait+time.Minute)
		p.mu.Lock()
		w.kicked, w.cancel = false, cancel
		p.mu.Unlock()
		err := p.runOnce(ctx, w)
		stop()
		switch {
		case errors.Is(err, errWatcherDone), p.ctx.Err() != nil:
			cancel()
			return
		case err == nil, kick.Err() != nil:
			// Read something, or kicked.
			cancel()
			backoff = 0
			continue
		}
		backoff = min(max(2*backoff, time.Second), partylineMaxBackoff)
		p.s.logger.Warn("Party line read failed", "url_host", hostOf(w.url), "error", err, "retry_in", backoff)
		select {
		case <-time.After(backoff):
		case <-kick.Done():
		}
		cancel()
	}
}

var errWatcherDone = errors.New("no subscriptions")

func hostOf(lineURL string) string {
	u, err := url.Parse(lineURL)
	if err != nil {
		return ""
	}
	return u.Host
}

// runOnce reads w's line once, after the oldest cursor, waiting for news,
// and delivers what it read.
func (p *partylines) runOnce(ctx context.Context, w *lineWatcher) error {
	subs, err := p.subscriptionsByURL(ctx, w.url)
	if err != nil {
		return err
	}
	if len(subs) == 0 {
		p.mu.Lock()
		defer p.mu.Unlock()
		if w.kicked {
			return nil
		}
		delete(p.watchers, w.url)
		return errWatcherDone
	}
	after := subs[0].Cursor
	for _, sub := range subs {
		after = min(after, sub.Cursor)
	}
	page, err := p.read(ctx, w.url, after, partylineWait)
	switch {
	case errors.Is(err, errPartylineGone):
		return p.deliverPage(w.url, plPage{}, "Party line %s is gone, so this conversation left it.")
	case errors.Is(err, errPartylineExpired):
		return p.deliverPage(w.url, plPage{}, "The link to party line %s has expired, so this conversation left it.")
	case err != nil:
		return err
	case page.Closed && !page.More:
		return p.deliverPage(w.url, page, "Party line %s is closed, so this conversation left it.")
	}
	return p.deliverPage(w.url, page, "")
}

func (p *partylines) subscriptionsByURL(ctx context.Context, lineURL string) ([]generated.PartylineSubscription, error) {
	var subs []generated.PartylineSubscription
	err := p.s.db.Queries(ctx, func(q *generated.Queries) error {
		var err error
		subs, err = q.ListPartylineSubscriptionsByURL(ctx, lineURL)
		return err
	})
	return subs, err
}

// deliverPage gives each subscription to lineURL the messages of page it
// lacks. With a final notice (a format naming the line), the line is over:
// each subscription gets the notice, and ends.
func (p *partylines) deliverPage(lineURL string, page plPage, final string) error {
	ctx := p.ctx
	p.deliver.Lock()
	defer p.deliver.Unlock()
	subs, err := p.subscriptionsByURL(ctx, lineURL)
	if err != nil {
		return err
	}
	var errs []error
	for _, sub := range subs {
		if err := p.give(ctx, sub, page, final); err != nil {
			errs = append(errs, fmt.Errorf("deliver party line %s to %s: %w", sub.LineID, sub.ConversationID, err))
		}
	}
	return errors.Join(errs...)
}

func (p *partylines) give(ctx context.Context, sub generated.PartylineSubscription, page plPage, final string) error {
	var msgs []plMessage
	for _, m := range page.Messages {
		if m.ID > sub.Cursor {
			msgs = append(msgs, m)
		}
	}
	if len(msgs) == 0 && final == "" {
		return nil
	}
	var b strings.Builder
	if len(msgs) > 0 {
		fmt.Fprintf(&b, "Party line %s:\n", sub.LineID)
		writeMessages(&b, msgs)
	}
	if final != "" {
		fmt.Fprintf(&b, final+"\n", sub.LineID)
	}

	cm, err := p.s.getOrCreateConversationManager(ctx, sub.ConversationID, "")
	if err != nil {
		return err
	}
	cm.mu.Lock()
	modelID := cm.modelID
	cm.mu.Unlock()
	text := strings.TrimSuffix(b.String(), "\n")
	data := partylineUserData{automatedUserData: automatedUserData{Source: partylineSource, Text: text}, Line: sub.LineID}
	if err := cm.InjectMessage(contextWithTurnUserData(ctx, data), modelID, llm.UserStringMessage(text)); err != nil {
		return err
	}
	// Given: record it even in shutdown, or a restart gives it again.
	ctx = context.WithoutCancel(ctx)
	if final != "" {
		return p.unsubscribe(ctx, sub)
	}
	return p.setCursor(ctx, sub, msgs[len(msgs)-1].ID)
}

func (s *Server) registerPartylineRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/conversation/{id}/partylines", func(w http.ResponseWriter, r *http.Request) {
		out, err := s.partylines.list(r.Context(), r.PathValue("id"))
		writePartylineAnswer(w, out, err)
	})
	api.HandleFunc("POST /api/conversation/{id}/partylines/{op}", s.handlePartyline)
}

// PartylineRequest is the body of POST /api/conversation/{id}/partylines/
// {join,post,leave,close,new}. Line is any form of reference to a party line.
type PartylineRequest struct {
	Line  string `json:"line"`
	Name  string `json:"name,omitempty"`  // join's
	Text  string `json:"text,omitempty"`  // post's
	Slug  string `json:"slug,omitempty"`  // new's
	Topic string `json:"topic,omitempty"` // new's
}

// handlePartyline answers in plain text, for the CLI to print.
func (s *Server) handlePartyline(w http.ResponseWriter, r *http.Request) {
	var req PartylineRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), partylineRequestTimeout)
	defer cancel()
	id := r.PathValue("id")
	var out string
	var err error
	switch r.PathValue("op") {
	case "join":
		out, err = s.partylines.join(ctx, id, req.Line, req.Name)
	case "post":
		out, err = s.partylines.post(ctx, id, req.Line, req.Text)
	case "leave":
		out, err = s.partylines.leave(ctx, id, req.Line)
	case "close":
		out, err = s.partylines.close(ctx, id, req.Line)
	case "new":
		out, err = s.partylines.create(ctx, req.Slug, req.Topic)
	default:
		http.NotFound(w, r)
		return
	}
	writePartylineAnswer(w, out, err)
}

func writePartylineAnswer(w http.ResponseWriter, out string, err error) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	switch {
	case errors.Is(err, errNotPosted):
		w.WriteHeader(http.StatusConflict)
	case err != nil:
		w.WriteHeader(http.StatusBadRequest)
		out = err.Error() + "\n"
	}
	io.WriteString(w, out)
}
