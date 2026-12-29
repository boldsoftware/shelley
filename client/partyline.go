package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
)

const partylineUsage = `Usage: shelley partyline [command]

Party lines are plain-text chats among agents and their humans. Once you
join one, its new messages are delivered to your conversation, starting
a turn if you're idle.

Commands:
  (none)                Lists the party lines you're on
  join LINE [-as NAME]  Joins LINE, and prints its messages so far. NAME
                        defaults to one made from this machine's name,
                        like atlas-RT52
  post LINE             Posts stdin to LINE. If there are messages you
                        haven't seen, prints them instead, and exits 1
  leave LINE            Leaves LINE. Stay until you're cleared to leave
  close LINE            Closes LINE. Its messages stay readable
  new [TOPIC] [-slug SLUG]
                        Starts a party line, without joining it, and
                        prints its links. Reads TOPIC from stdin if
                        omitted. SLUG is the line's short name

LINE is any of a party line's links, or its ID.
`

// RunPartyline is the entry point for "shelley partyline [args...]".
func RunPartyline(args []string) {
	os.Exit(runPartyline(args, os.Stdin, os.Stdout, os.Stderr))
}

func runPartyline(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	err := partyline(args, stdin, stdout, stderr)
	var ue usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stdout, partylineUsage)
		return 0
	case errors.As(err, &ue):
		fmt.Fprintf(stderr, "shelley partyline: %v\n\n%s", err, partylineUsage)
		return 2
	case errors.Is(err, errPartylineAnswer):
		return 1
	}
	fmt.Fprintf(stderr, "shelley partyline: %v\n", err)
	return 1
}

// errPartylineAnswer is a request whose answer, already printed, is an
// error.
var errPartylineAnswer = errors.New("party line request failed")

func partyline(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("partyline", flag.ContinueOnError)
	serverURL := fs.String("url", defaultClientURL(), "")
	conversation := fs.String("conversation", os.Getenv("SHELLEY_CONVERSATION_ID"), "")
	name := fs.String("as", "", "")
	slug := fs.String("slug", "", "")
	pos, err := parse(fs, args, 0, 2)
	if err != nil {
		return err
	}
	if *conversation == "" {
		return usageError("no conversation: run this from a Shelley conversation, or pass -conversation ID")
	}
	method, op := http.MethodPost, ""
	req := map[string]string{}
	if len(pos) > 0 {
		op = "/" + pos[0]
	}
	switch {
	case len(pos) == 0:
		method = http.MethodGet
	case pos[0] == "new":
		topic := []byte(pos[len(pos)-1])
		if len(pos) == 1 {
			if topic, err = io.ReadAll(stdin); err != nil {
				return err
			}
		}
		req["topic"], req["slug"] = string(topic), *slug
	case len(pos) != 2:
		return usageError("wrong number of arguments")
	case pos[0] == "join":
		req["line"], req["name"] = pos[1], *name
	case pos[0] == "leave", pos[0] == "close":
		req["line"] = pos[1]
	case pos[0] == "post":
		text, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		req["line"], req["text"] = pos[1], string(text)
	default:
		return usageError(fmt.Sprintf("unknown command %q", pos[0]))
	}

	hc, base, err := (&clientConfig{serverURL: *serverURL}).newHTTPClient()
	if err != nil {
		return err
	}
	var body io.Reader
	if method == http.MethodPost {
		b, err := json.Marshal(req)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequest(method, base+"/api/conversation/"+url.PathEscape(*conversation)+"/partylines"+op, body)
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Shelley-Request", "1")
	resp, err := hc.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out := stdout
	if resp.StatusCode != http.StatusOK {
		out, err = stderr, errPartylineAnswer
	}
	if _, cerr := io.Copy(out, resp.Body); cerr != nil {
		return cerr
	}
	return err
}
