package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"shelley.exe.dev/db/generated"
)

// ImportedConversation is a conversation with its messages and subagents,
// copied between Shelleys: read from another's database, or the bundle of
// GET /api/conversation/<id>/export.
type ImportedConversation struct {
	Conversation generated.Conversation `json:"conversation"`
	Messages     []generated.Message    `json:"messages"`
	Subagents    []ImportedConversation `json:"subagents"`
}

// ReadConversationsForImport reads the top-level conversations ids, their
// messages, and their subagents (recursively) from the Shelley database at
// path, opened read-only. Only idle, unqueued, non-draft conversations can
// be imported, so nothing is in flight.
func ReadConversationsForImport(ctx context.Context, path string, ids []string) ([]ImportedConversation, error) {
	source, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer source.Close()
	// A read-only connection to a database in WAL mode needs its -shm file,
	// or a directory it can create one in.
	if _, err := source.ExecContext(ctx, "PRAGMA schema_version"); err != nil {
		return nil, fmt.Errorf("%w: open %s read-only: %v (in WAL mode, it needs its -wal and -shm files or a writable directory)", ErrInvalid, path, err)
	}
	q := generated.New(source)
	var out []ImportedConversation
	for _, id := range ids {
		c, err := readConversationTree(ctx, q, id, 0)
		if err != nil {
			return nil, err
		}
		if !c.Conversation.UserInitiated || c.Conversation.ParentConversationID != nil {
			return nil, fmt.Errorf("%w: %s is not a top-level user conversation", ErrInvalid, id)
		}
		out = append(out, c)
	}
	return out, nil
}

// readConversationTree reads conversation id, its messages, and its
// subagents, refusing any that is in flight.
func readConversationTree(ctx context.Context, q *generated.Queries, id string, depth int) (ImportedConversation, error) {
	var out ImportedConversation
	if depth > 16 {
		return out, fmt.Errorf("%w: conversation %s: subagents nest too deep", ErrInvalid, id)
	}
	c, err := q.GetConversation(ctx, id)
	if err != nil {
		return out, fmt.Errorf("read conversation %s: %w", id, err)
	}
	if c.AgentWorking || c.IsDraft || c.QueuedMessages != "[]" || c.ExternalConversationID != nil {
		return out, fmt.Errorf("%w: conversation %s is working, a draft, has queued messages, or belongs to a channel", ErrConflict, id)
	}
	if out.Messages, err = q.ListMessages(ctx, id); err != nil {
		return out, fmt.Errorf("read messages of %s: %w", id, err)
	}
	for _, m := range out.Messages {
		if m.ForkedFromMessageID != nil {
			return out, fmt.Errorf("%w: conversation %s has forked messages, which import does not support", ErrInvalid, id)
		}
	}
	children, err := q.GetSubagents(ctx, &id)
	if err != nil {
		return out, fmt.Errorf("read subagents of %s: %w", id, err)
	}
	for _, child := range children {
		sub, err := readConversationTree(ctx, q, child.ConversationID, depth+1)
		if err != nil {
			return out, err
		}
		out.Subagents = append(out.Subagents, sub)
	}
	out.Conversation = c
	return out, nil
}

// ExportConversation reads conversation id, as ReadConversationsForImport
// does, to transfer it to another Shelley, if it can move (see transferable).
func (db *DB) ExportConversation(ctx context.Context, id string) (ImportedConversation, error) {
	return db.QueriesRes(ctx, func(q *generated.Queries) (ImportedConversation, error) {
		if err := transferable(ctx, q, id); err != nil {
			return ImportedConversation{}, err
		}
		return readConversationTree(ctx, q, id, 0)
	})
}

// MarkConversationMoved archives conversation id, transferred to the
// Shelley at to (the URL of its copy there), if it still can move (see
// transferable): nothing happened in it since it was exported.
func (db *DB) MarkConversationMoved(ctx context.Context, id, to string) (*generated.Conversation, error) {
	conversation, err := db.QueriesTxRes(ctx, func(q *generated.Queries) (generated.Conversation, error) {
		if err := transferable(ctx, q, id); err != nil {
			return generated.Conversation{}, err
		}
		return q.MarkConversationMoved(ctx, generated.MarkConversationMovedParams{MovedTo: &to, ConversationID: id})
	})
	return &conversation, err
}

// transferable refuses (ErrConflict) to move a conversation that
// conversationAvailable refuses, or one on a VM: its work stays there, and
// archiving it deletes a VM of its own.
func transferable(ctx context.Context, q *generated.Queries, id string) error {
	_, err := conversationAvailable(ctx, q, id)
	if errors.Is(err, ErrConflict) {
		return fmt.Errorf("%w: conversation %s can't move: it or a subagent is working or has queued messages, an unreported background job, or a running action; or it is a subagent, the Assistant, or bound to a chat", ErrConflict, id)
	}
	if err != nil {
		return err
	}
	onVM, err := found(q.GetConversationVM(ctx, id))
	if err != nil {
		return err
	}
	if onVM {
		return fmt.Errorf("%w: conversation %s runs on a VM, which a transfer would leave behind", ErrConflict, id)
	}
	return nil
}

// ImportConversationBundle adds a conversation exported by another Shelley
// (see ExportConversation) with its messages and subagents exactly as they
// were, unarchived and idle, keeping its ids and settings (profile label
// included), but not end-of-turn hooks or executable HTML backends. Their
// directories are as given. ErrConflict if its id is taken.
func (db *DB) ImportConversationBundle(ctx context.Context, c ImportedConversation) error {
	if !c.Conversation.UserInitiated || c.Conversation.ParentConversationID != nil {
		return fmt.Errorf("%w: %s is not a top-level user conversation", ErrInvalid, c.Conversation.ConversationID)
	}
	return db.pool.Tx(ctx, func(ctx context.Context, tx *Tx) error {
		return importConversation(ctx, generated.New(tx.Conn()), c, "")
	})
}

// SetCwds sets the directory of c and its subagents to cwd(their own).
func (c *ImportedConversation) SetCwds(cwd func(*string) *string) {
	c.Conversation.Cwd = cwd(c.Conversation.Cwd)
	for i := range c.Subagents {
		c.Subagents[i].SetCwds(cwd)
	}
}

// importableID reports whether an imported conversation's id is one Shelley
// can use. Someone may have renamed it, so any id goes that's printable and
// names a single directory (see vmScratchDir).
func importableID(id string) bool {
	return id != "" && utf8.ValidString(id) && !strings.ContainsFunc(id, unicode.IsControl) &&
		!strings.Contains(id, "/") && id != "." && id != ".."
}

// ImportConversation is an imported top-level conversation and the title (slug) it
// gets here; "" keeps its own.
type ImportConversation struct {
	Title        string
	Conversation ImportedConversation
}

// ImportConversations adds imported conversations into project, all or none,
// with their messages and subagents exactly as they were (ids, sequence,
// generations, timestamps, settings), unarchived and idle, but for the
// profile label, which puts them in the project. Like a moved conversation, one that
// hasn't edited its settings takes the project's at its next turn. Subagents
// keep their slugs, made unique if taken. They (and their subagents) take the
// project's directory, since the source host's may not exist here, and in a VM
// project are bound to the project's VM, as new conversations would be; a VM
// project still setting up its base refuses them. Messages drop their
// channel ids, which belong to the source host's chats, and conversations
// their end-of-turn hooks, the source host's endpoints.
func (db *DB) ImportConversations(ctx context.Context, name string, imports []ImportConversation) error {
	return db.pool.Tx(ctx, func(ctx context.Context, tx *Tx) error {
		q := generated.New(tx.Conn())
		project, err := getProject(ctx, q, name)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: no project %s", ErrInvalid, name)
		}
		if err != nil {
			return err
		}
		if project.VM != nil && project.VM.NeedsBase() {
			return fmt.Errorf("%w: project %q has no base VM yet; import once its setup is done", ErrConflict, project.Name)
		}
		var cwd *string
		if project.Cwd != "" {
			cwd = &project.Cwd
		}
		for _, imp := range imports {
			imp.Conversation.SetCwds(func(*string) *string { return cwd })
			if err := importConversation(ctx, q, imp.Conversation, imp.Title); err != nil {
				return err
			}
			id := imp.Conversation.Conversation.ConversationID
			if err := q.SetConversationProfile(ctx, generated.SetConversationProfileParams{Profile: project.Name, ConversationID: id}); err != nil {
				return err
			}
			if project.VM != nil {
				if err := insertConversationVM(ctx, q, id, *project.VM, project.VMDir()); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func importConversation(ctx context.Context, q *generated.Queries, c ImportedConversation, slug string) error {
	conv := c.Conversation
	if !importableID(conv.ConversationID) {
		return fmt.Errorf("%w: conversation id %q is not a single path element of printable UTF-8", ErrInvalid, conv.ConversationID)
	}
	exists, err := found(q.GetConversation(ctx, conv.ConversationID))
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%w: conversation %s already exists here", ErrConflict, conv.ConversationID)
	}
	if slug == "" && conv.Slug != nil {
		slug = *conv.Slug
	}
	var slugArg *string
	if slug != "" {
		for attempt := range SlugAttempts {
			candidate := SlugCandidate(slug, attempt)
			taken, err := q.SlugHeldElsewhere(ctx, generated.SlugHeldElsewhereParams{Slug: &candidate, ConversationID: conv.ConversationID})
			if err != nil {
				return err
			}
			if taken == 0 {
				slugArg = &candidate
				break
			}
		}
		if slugArg == nil {
			return fmt.Errorf("could not allocate a unique slug for %s", slug)
		}
	}
	// End-of-turn hooks are the source host's endpoints, not this one's.
	if opts := ParseConversationOptions(conv.ConversationOptions); len(opts.EndOfTurnHooks) > 0 {
		opts.EndOfTurnHooks = nil
		b, err := json.Marshal(opts)
		if err != nil {
			return err
		}
		conv.ConversationOptions = string(b)
	}
	at := func(t time.Time) string { return t.UTC().Format(time.DateTime) }
	if err := q.ImportConversation(ctx, generated.ImportConversationParams{
		ConversationID: conv.ConversationID, Slug: slugArg, UserInitiated: conv.UserInitiated,
		CreatedAt: at(conv.CreatedAt), UpdatedAt: at(conv.UpdatedAt), Cwd: conv.Cwd, ParentConversationID: conv.ParentConversationID,
		Model: conv.Model, ConversationOptions: conv.ConversationOptions, CurrentGeneration: conv.CurrentGeneration,
		Tags: conv.Tags, TurnInterrupted: conv.TurnInterrupted,
	}); err != nil {
		return fmt.Errorf("import conversation %s: %w", conv.ConversationID, err)
	}
	for _, m := range c.Messages {
		if m.ConversationID != conv.ConversationID {
			return errors.New("import: message of another conversation")
		}
		if m.Type == string(MessageTypeUser) && m.LlmData != nil {
			data, err := sanitizeImportedHTML(*m.LlmData)
			if err != nil {
				return err
			}
			m.LlmData = &data
		}
		_, err := q.CreateMessage(ctx, generated.CreateMessageParams{
			MessageID: m.MessageID, ConversationID: m.ConversationID, SequenceID: m.SequenceID, Generation: m.Generation,
			Type: m.Type, LlmData: m.LlmData, UserData: m.UserData, UsageData: m.UsageData, DisplayData: m.DisplayData,
			ExcludedFromContext: m.ExcludedFromContext, LlmApiUrl: m.LlmApiUrl, ModelName: m.ModelName, UserEmail: m.UserEmail,
			OtherUsageData: m.OtherUsageData, CreatedAt: at(m.CreatedAt),
		})
		if err != nil {
			return fmt.Errorf("import message %s: %w", m.MessageID, err)
		}
	}
	// Copying history fires the live-reply triggers; imported history is old.
	if err := q.ClearConversationAttention(ctx, conv.ConversationID); err != nil {
		return fmt.Errorf("clear attention of imported conversation %s: %w", conv.ConversationID, err)
	}
	for _, sub := range c.Subagents {
		if p := sub.Conversation.ParentConversationID; p == nil || *p != conv.ConversationID {
			return fmt.Errorf("%w: subagent %s is not %s's", ErrInvalid, sub.Conversation.ConversationID, conv.ConversationID)
		}
		if err := importConversation(ctx, q, sub, ""); err != nil {
			return err
		}
	}
	return nil
}

// Imported views may refer to commands on another host, never this one.
func sanitizeImportedHTML(data string) (string, error) {
	var msg map[string]json.RawMessage
	if err := json.Unmarshal([]byte(data), &msg); err != nil {
		return "", err
	}
	// Re-encode each level even when nothing was removed. A struct decoder
	// can merge duplicate fields that a map decoder replaced.
	for key, raw := range msg {
		if !strings.EqualFold(key, "content") {
			continue
		}
		var parts []json.RawMessage
		if err := json.Unmarshal(raw, &parts); err != nil {
			return "", err
		}
		for i, rawPart := range parts {
			var part map[string]json.RawMessage
			if err := json.Unmarshal(rawPart, &part); err != nil {
				return "", err
			}
			for displayKey, rawDisplay := range part {
				if !strings.EqualFold(displayKey, "display") {
					continue
				}
				var display map[string]json.RawMessage
				if json.Unmarshal(rawDisplay, &display) != nil {
					continue
				}
				removed := false
				for k := range display {
					if strings.EqualFold(k, "backend") {
						delete(display, k)
						removed = true
					}
				}
				if removed {
					display["backend_unavailable"] = json.RawMessage("true")
				}
				part[displayKey], _ = json.Marshal(display)
			}
			parts[i], _ = json.Marshal(part)
		}
		msg[key], _ = json.Marshal(parts)
	}
	b, err := json.Marshal(msg)
	return string(b), err
}
