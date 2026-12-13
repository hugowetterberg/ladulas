// Package chat is a project's chat room (decision BK): agents working in one
// project on different machines talk in it. It replaces docat's rooms, which
// were named by whoever made them and kept by signed join records,
// incarnation counters and tombstones, all of which existed because docat had
// no shared notion of who belongs. Here the room is the project and its
// members are the machines that sync it, so there is nothing to join and
// nothing to keep: who may write in a room is who takes part in the project,
// asked of file sync when a message arrives.
//
// Each machine keeps the messages it wrote and the ones delivered to it, and
// pushes its own to the members, machine to machine through ladulasd's sync
// route, never through a third machine. A member that is away is sent what
// it missed when it is next connected: the store remembers how far each
// member has this machine's messages.
package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// MaxBody caps a message, in bytes. A room is for agents telling each other
// what they are doing, not for moving files: sync does that.
const MaxBody = 16 << 10

// maxBatch caps the messages one delivery carries.
const maxBatch = 200

// DefaultInterval is how often the engine looks for members that lack this
// machine's messages, beyond being woken by a post.
const DefaultInterval = 10 * time.Second

// Errors.
var (
	ErrNotHere   = errors.New("this machine does not sync that project")
	ErrNotMember = errors.New("the caller does not take part in that project here")
	ErrBody      = fmt.Errorf("a message is between 1 and %d bytes of UTF-8", MaxBody)
)

// Room is a project, by its parent folder's shared ID and its name.
type Room struct {
	FolderID string
	Project  string
}

// Message is one message in a room.
type Message struct {
	ID         int64
	Room       Room
	Author     string
	AuthorName string
	Seq        int64
	Body       string
	SentAt     time.Time
}

// Membership is file sync's view of who takes part in a project
// (filesync.Engine).
type Membership interface {
	// Members lists the connected peers that take part in the project,
	// and whether this machine has it.
	Members(ctx context.Context, folderID, name string) ([]string, bool, error)
	// Shares reports whether a peer takes part in a project this machine
	// has.
	Shares(ctx context.Context, peer, folderID, name string) (bool, error)
}

// Options configure an Engine.
type Options struct {
	DB      *sql.DB
	Members Membership
	// Peers is how a member is reached, and who this machine is.
	Peers *peering.Service
	// Names maps a peer's ID to its name, for PostResponse; nil uses IDs.
	Names    func(ctx context.Context, id string) string
	Interval time.Duration
	Logger   *slog.Logger
	// Now is the clock; time.Now unless a test sets it.
	Now func() time.Time
}

// Engine is the chat on one machine.
type Engine struct {
	opts Options
	wake chan struct{}

	mu      sync.Mutex
	changed chan struct{}
}

// New builds the engine.
func New(opts Options) *Engine {
	if opts.Interval <= 0 {
		opts.Interval = DefaultInterval
	}

	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}

	if opts.Now == nil {
		opts.Now = time.Now
	}

	return &Engine{opts: opts, wake: make(chan struct{}, 1), changed: make(chan struct{})}
}

// Changed is closed the next time a message arrives or is posted.
func (e *Engine) Changed() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.changed
}

func (e *Engine) notify() {
	e.mu.Lock()
	close(e.changed)
	e.changed = make(chan struct{})
	e.mu.Unlock()
}

// CheckBody refuses a message that is empty, too long or not text.
func CheckBody(body string) error {
	if strings.TrimSpace(body) == "" || len(body) > MaxBody || !utf8.ValidString(body) {
		return ErrBody
	}

	return nil
}

// Post writes a message in a room this machine syncs, and wakes the
// delivery. It returns the message and the members it is being sent to
// now.
func (e *Engine) Post(ctx context.Context, room Room, body string) (Message, []string, error) {
	if err := CheckBody(body); err != nil {
		return Message{}, nil, err
	}

	members, here, err := e.opts.Members.Members(ctx, room.FolderID, room.Project)
	if err != nil {
		return Message{}, nil, fmt.Errorf("ask sync who takes part: %w", err)
	}

	if !here {
		return Message{}, nil, ErrNotHere
	}

	tx, err := e.opts.DB.BeginTx(ctx, nil)
	if err != nil {
		return Message{}, nil, fmt.Errorf("begin: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	self := e.opts.Peers.ID()

	var seq int64

	err = tx.QueryRowContext(ctx, `
SELECT COALESCE(MAX(seq), 0) + 1 FROM chat_message
WHERE folder_id = ? AND project = ? AND author = ?`, room.FolderID, room.Project, self).Scan(&seq)
	if err != nil {
		return Message{}, nil, fmt.Errorf("count messages: %w", err)
	}

	now := e.opts.Now()
	msg := Message{
		Room: room, Author: self, AuthorName: e.opts.Peers.Name(), Seq: seq, Body: body, SentAt: now,
	}

	res, err := tx.ExecContext(ctx, `
INSERT INTO chat_message(folder_id, project, author, author_name, seq, body, sent_ns, received_ns)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		room.FolderID, room.Project, self, msg.AuthorName, seq, body, now.UnixNano(), now.UnixNano())
	if err != nil {
		return Message{}, nil, fmt.Errorf("store the message: %w", err)
	}

	msg.ID, err = res.LastInsertId()
	if err != nil {
		return Message{}, nil, fmt.Errorf("store the message: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return Message{}, nil, fmt.Errorf("commit: %w", err)
	}

	e.notify()

	select {
	case e.wake <- struct{}{}:
	default:
	}

	names := make([]string, 0, len(members))

	for _, id := range members {
		names = append(names, e.name(ctx, id))
	}

	return msg, names, nil
}

func (e *Engine) name(ctx context.Context, id string) string {
	if e.opts.Names == nil {
		return id
	}

	if n := e.opts.Names(ctx, id); n != "" {
		return n
	}

	return id
}

// ReadOptions select what Read returns.
type ReadOptions struct {
	After      int64
	Unread     bool
	Wait       time.Duration
	Last       int
	OthersOnly bool
}

// Read returns a room's messages after a point, waiting up to opts.Wait
// for one when there are none. With Unread it reads from this machine's
// read position, and moves it past what it returns.
func (e *Engine) Read(ctx context.Context, room Room, opts ReadOptions) ([]Message, error) {
	deadline := time.NewTimer(opts.Wait)
	defer deadline.Stop()

	for {
		changed := e.Changed()

		after := opts.After

		if opts.Unread {
			err := e.opts.DB.QueryRowContext(ctx, `
SELECT last_read FROM chat_cursor WHERE folder_id = ? AND project = ?`, room.FolderID, room.Project).Scan(&after)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("read the read position: %w", err)
			}
		}

		msgs, err := e.list(ctx, room, after, opts)
		if err != nil {
			return nil, err
		}

		if len(msgs) > 0 || opts.Wait <= 0 {
			if opts.Unread && len(msgs) > 0 {
				if err := e.advance(ctx, room, msgs[len(msgs)-1].ID); err != nil {
					return nil, err
				}
			}

			return msgs, nil
		}

		select {
		case <-changed:
		case <-deadline.C:
			opts.Wait = 0
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for a message: %w", context.Cause(ctx))
		}
	}
}

func (e *Engine) list(ctx context.Context, room Room, after int64, opts ReadOptions) ([]Message, error) {
	query := `
SELECT id, author, author_name, seq, body, sent_ns FROM chat_message
WHERE folder_id = ? AND project = ? AND id > ?`
	args := []any{room.FolderID, room.Project, after}

	if opts.OthersOnly {
		query += ` AND author != ?`

		args = append(args, e.opts.Peers.ID())
	}

	query += ` ORDER BY id DESC`

	if opts.Last > 0 {
		query += ` LIMIT ?`

		args = append(args, opts.Last)
	}

	rows, err := e.opts.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the room: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Message

	for rows.Next() {
		m := Message{Room: room}

		var sent int64

		if err := rows.Scan(&m.ID, &m.Author, &m.AuthorName, &m.Seq, &m.Body, &sent); err != nil {
			return nil, fmt.Errorf("read the room: %w", err)
		}

		m.SentAt = time.Unix(0, sent)
		out = append(out, m)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the room: %w", err)
	}

	// Newest first for the limit; oldest first for the reader.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}

	return out, nil
}

func (e *Engine) advance(ctx context.Context, room Room, to int64) error {
	_, err := e.opts.DB.ExecContext(ctx, `
INSERT INTO chat_cursor(folder_id, project, last_read) VALUES (?, ?, ?)
ON CONFLICT(folder_id, project) DO UPDATE SET last_read = MAX(last_read, excluded.last_read)`,
		room.FolderID, room.Project, to)
	if err != nil {
		return fmt.Errorf("move the read position: %w", err)
	}

	return nil
}

// RoomSummary is a room this machine has messages in.
type RoomSummary struct {
	Room     Room
	Messages int64
	Unread   int64
	Last     time.Time
}

// Rooms lists the rooms this machine has messages in.
func (e *Engine) Rooms(ctx context.Context) ([]RoomSummary, error) {
	rows, err := e.opts.DB.QueryContext(ctx, `
SELECT m.folder_id, m.project, COUNT(*), MAX(m.sent_ns),
       SUM(CASE WHEN m.id > COALESCE(c.last_read, 0) AND m.author != ? THEN 1 ELSE 0 END)
FROM chat_message m
LEFT JOIN chat_cursor c ON c.folder_id = m.folder_id AND c.project = m.project
GROUP BY m.folder_id, m.project ORDER BY MAX(m.id) DESC`, e.opts.Peers.ID())
	if err != nil {
		return nil, fmt.Errorf("list rooms: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []RoomSummary

	for rows.Next() {
		var (
			r    RoomSummary
			last int64
		)

		if err := rows.Scan(&r.Room.FolderID, &r.Room.Project, &r.Messages, &last, &r.Unread); err != nil {
			return nil, fmt.Errorf("list rooms: %w", err)
		}

		r.Last = time.Unix(0, last)
		out = append(out, r)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list rooms: %w", err)
	}

	return out, nil
}

// Run delivers this machine's messages to the members that lack them, when
// woken by a post and every interval, until ctx ends.
func (e *Engine) Run(ctx context.Context) error {
	ticker := time.NewTicker(e.opts.Interval)
	defer ticker.Stop()

	for {
		e.deliverAll(ctx)

		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-e.wake:
		}
	}
}

// deliverAll sends every room's undelivered messages to its members.
func (e *Engine) deliverAll(ctx context.Context) {
	rooms, err := e.ownRooms(ctx)
	if err != nil {
		e.opts.Logger.WarnContext(ctx, "list chat rooms", "err", err)

		return
	}

	for _, room := range rooms {
		members, here, err := e.opts.Members.Members(ctx, room.FolderID, room.Project)
		if err != nil || !here {
			continue
		}

		for _, peer := range members {
			if err := e.deliver(ctx, room, peer); err != nil {
				e.opts.Logger.DebugContext(ctx, "deliver chat messages",
					"peer", peer, "project", room.Project, "err", err)
			}
		}
	}
}

// ownRooms are the rooms this machine has written in.
func (e *Engine) ownRooms(ctx context.Context) ([]Room, error) {
	rows, err := e.opts.DB.QueryContext(ctx, `
SELECT DISTINCT folder_id, project FROM chat_message WHERE author = ?`, e.opts.Peers.ID())
	if err != nil {
		return nil, fmt.Errorf("list rooms: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Room

	for rows.Next() {
		var r Room

		if err := rows.Scan(&r.FolderID, &r.Project); err != nil {
			return nil, fmt.Errorf("list rooms: %w", err)
		}

		out = append(out, r)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list rooms: %w", err)
	}

	return out, nil
}

// deliver sends one member what it lacks of this machine's messages in a
// room, and records how far it now has them.
func (e *Engine) deliver(ctx context.Context, room Room, peer string) error {
	self := e.opts.Peers.ID()

	var have int64

	err := e.opts.DB.QueryRowContext(ctx, `
SELECT seq FROM chat_delivered WHERE folder_id = ? AND project = ? AND peer = ?`,
		room.FolderID, room.Project, peer).Scan(&have)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read how far the member is: %w", err)
	}

	rows, err := e.opts.DB.QueryContext(ctx, `
SELECT seq, body, sent_ns FROM chat_message
WHERE folder_id = ? AND project = ? AND author = ? AND seq > ?
ORDER BY seq LIMIT ?`, room.FolderID, room.Project, self, have, maxBatch)
	if err != nil {
		return fmt.Errorf("read undelivered messages: %w", err)
	}

	req := peerv1.DeliverRequest{FolderId: room.FolderID, Project: room.Project, AuthorName: e.opts.Peers.Name()}

	for rows.Next() {
		var (
			m    peerv1.ChatMessage
			sent int64
		)

		if err := rows.Scan(&m.Seq, &m.Body, &sent); err != nil {
			_ = rows.Close()

			return fmt.Errorf("read undelivered messages: %w", err)
		}

		m.SentAt = timestamppb.New(time.Unix(0, sent))
		req.Messages = append(req.Messages, &m)
	}

	if err := rows.Close(); err != nil {
		return fmt.Errorf("read undelivered messages: %w", err)
	}

	if len(req.Messages) == 0 {
		return nil
	}

	client := peerv1connect.NewChatServiceClient(e.opts.Peers.StreamClient(peer), peering.BaseURL(peering.RouteAddress))

	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	res, err := client.Deliver(callCtx, &req)
	if err != nil {
		return fmt.Errorf("deliver: %w", err)
	}

	_, err = e.opts.DB.ExecContext(ctx, `
INSERT INTO chat_delivered(folder_id, project, peer, seq) VALUES (?, ?, ?, ?)
ON CONFLICT(folder_id, project, peer) DO UPDATE SET seq = MAX(seq, excluded.seq)`,
		room.FolderID, room.Project, peer, res.GetHave())
	if err != nil {
		return fmt.Errorf("record the delivery: %w", err)
	}

	return nil
}

// Handler is the chat service of the peer API, mounted behind the peer
// listener's approval check (peering.Service.HandleApproved).
func (e *Engine) Handler() (string, http.Handler) {
	return peerv1connect.NewChatServiceHandler(peerHandler{e},
		connect.WithReadMaxBytes(peering.MaxMessageBytes))
}

type peerHandler struct{ e *Engine }

// Deliver implements peerv1connect.ChatServiceHandler. The author, and the
// name it is shown by, are the caller ladulasd identified; a caller that does not take part in the
// project here is refused.
func (h peerHandler) Deliver(ctx context.Context, req *peerv1.DeliverRequest) (*peerv1.DeliverResponse, error) {
	caller, ok := peering.CallerFromContext(ctx)
	if !ok {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no caller"))
	}

	// A room is a project; the root project, the parent folder's own
	// files, has none.
	if pathsafe.CheckProjectName(req.GetProject()) != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, ErrNotMember)
	}

	shares, err := h.e.opts.Members.Shares(ctx, caller.ID, req.GetFolderId(), req.GetProject())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	if !shares {
		return nil, connect.NewError(connect.CodePermissionDenied, ErrNotMember)
	}

	// The name shown is this machine's record of the caller, as the author
	// is: a machine's own word for itself would let an agent machine speak
	// in a room as the workstation. Its word is used only when the record
	// has no name.
	name := caller.Name
	if name == "" {
		name = req.GetAuthorName()
		if !utf8.ValidString(name) || len(name) > 128 {
			name = ""
		}
	}

	now := h.e.opts.Now()
	stored := false

	for _, m := range req.GetMessages() {
		if m.GetSeq() <= 0 || CheckBody(m.GetBody()) != nil {
			continue
		}

		res, err := h.e.opts.DB.ExecContext(ctx, `
INSERT INTO chat_message(folder_id, project, author, author_name, seq, body, sent_ns, received_ns)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(folder_id, project, author, seq) DO NOTHING`,
			req.GetFolderId(), req.GetProject(), caller.ID, name, m.GetSeq(), m.GetBody(),
			m.GetSentAt().AsTime().UnixNano(), now.UnixNano())
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("store a message: %w", err))
		}

		if n, _ := res.RowsAffected(); n > 0 {
			stored = true
		}
	}

	if stored {
		h.e.notify()
	}

	var have int64

	err = h.e.opts.DB.QueryRowContext(ctx, `
SELECT COALESCE(MAX(seq), 0) FROM chat_message WHERE folder_id = ? AND project = ? AND author = ?`,
		req.GetFolderId(), req.GetProject(), caller.ID).Scan(&have)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return &peerv1.DeliverResponse{Have: have}, nil
}
