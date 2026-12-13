// Package rulesync replicates rules between peers: ignore and demotion
// rules and large-file approvals, which the rules package keeps as rows
// with version vectors and tombstones.
//
// Every peer follows every other approved peer with one long-lived
// RuleSyncService/Follow stream. The followed peer sends every row that
// changed after the follower's cursor, tombstones included, and then each
// change as it is committed. The follower merges the rows (see
// rules.Store.Merge) and acknowledges them with Ack; a tombstone is
// released once every paired peer has acknowledged it and this machine has
// received what each peer sent back of it (see Engine.promote).
package rulesync

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
)

// MinProtocol is the peer protocol version rule sync needs. It came with
// file sync's version 2; a peer of version 2 that predates rule sync
// answers Unimplemented, and is asked again at the next dial.
const MinProtocol = 2

// Defaults for Options.
const (
	DefaultDialInterval        = 15 * time.Second
	DefaultMaintenanceInterval = time.Minute
)

// batchSize is the most rule rows sent in one message. Rows are small; a
// batch stays far below the message size limit.
const batchSize = 500

// Options configures an Engine.
type Options struct {
	DB    *sql.DB
	Rules *rules.Store
	Peers *peering.Service
	// Logger defaults to discarding.
	Logger *slog.Logger

	// DialInterval is how often peers that are not followed are dialed.
	DialInterval time.Duration
	// MaintenanceInterval is how often tombstones are released besides
	// on every acknowledgement.
	MaintenanceInterval time.Duration

	// Protect asks the approval engine whether to make a rule a person's,
	// as an agent machine asked (decision BM). Nil answers such requests
	// Unavailable.
	Protect ProtectDecider

	// BeforeMerge, if set, is called with the peer before a batch of its
	// rows is merged, and the merge waits for it to return. For tests, to
	// hold a peer's rows back.
	BeforeMerge func(peer string)
}

// Engine is the rule replication subsystem of a daemon.
type Engine struct {
	opts    Options
	db      *sql.DB
	rules   *rules.Store
	peers   *peering.Service
	log     *slog.Logger
	indexID string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	wake   chan struct{}

	mu        sync.Mutex
	closed    bool
	following map[string]context.CancelFunc
	serving   map[string]map[*int]context.CancelFunc
}

// New creates the engine, and stamps rules written before replication so
// that they reach the peers.
func New(ctx context.Context, opts Options) (*Engine, error) {
	if opts.DB == nil || opts.Rules == nil || opts.Peers == nil {
		return nil, errors.New("rulesync: database, rules and peers are required")
	}

	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}

	if opts.DialInterval <= 0 {
		opts.DialInterval = DefaultDialInterval
	}

	if opts.MaintenanceInterval <= 0 {
		opts.MaintenanceInterval = DefaultMaintenanceInterval
	}

	e := Engine{
		opts:      opts,
		db:        opts.DB,
		rules:     opts.Rules,
		peers:     opts.Peers,
		log:       opts.Logger,
		wake:      make(chan struct{}, 1),
		following: make(map[string]context.CancelFunc),
		serving:   make(map[string]map[*int]context.CancelFunc),
	}

	// Not derived from ctx: the engine lives until Close.
	e.ctx, e.cancel = context.WithCancel(context.Background())

	var err error

	e.indexID, err = indexID(ctx, opts.DB)
	if err != nil {
		return nil, err
	}

	n, err := opts.Rules.Stamp(ctx)
	if err != nil {
		return nil, fmt.Errorf("stamp rules: %w", err)
	}

	if n > 0 {
		e.log.InfoContext(ctx, "stamped rules for replication", "rules", n)
	}

	opts.Peers.OnForget(e.peerForgotten)

	return &e, nil
}

// indexID returns the ID of this machine's index, which file sync shares:
// a new state database gets a new one, which tells peers that the
// sequence numbers they remember mean nothing any more.
func indexID(ctx context.Context, db *sql.DB) (string, error) {
	var b [16]byte

	_, err := rand.Read(b[:])
	if err != nil {
		return "", fmt.Errorf("generate index ID: %w", err)
	}

	_, err = db.ExecContext(ctx, `
INSERT INTO meta(key, value) VALUES ('index_id', ?) ON CONFLICT(key) DO NOTHING`,
		hex.EncodeToString(b[:]))
	if err != nil {
		return "", fmt.Errorf("write index ID: %w", err)
	}

	var id string

	err = db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'index_id'`).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("read index ID: %w", err)
	}

	return id, nil
}

// Handler is the rule sync service of the peer API. It must be mounted
// behind the peer listener's approval check.
func (e *Engine) Handler() (string, http.Handler) {
	return peerv1connect.NewRuleSyncServiceHandler(e,
		connect.WithReadMaxBytes(peering.MaxMessageBytes))
}

func (e *Engine) enter() bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed {
		return false
	}

	e.wg.Add(1)

	return true
}

// Run follows every paired peer until ctx is cancelled.
func (e *Engine) Run(ctx context.Context) error {
	if !e.enter() {
		return errors.New("rulesync: engine is closed")
	}

	defer e.wg.Done()

	stop := context.AfterFunc(ctx, e.cancel)
	defer stop()

	dial := time.NewTicker(e.opts.DialInterval)
	defer dial.Stop()

	maintain := time.NewTicker(e.opts.MaintenanceInterval)
	defer maintain.Stop()

	e.release(e.ctx)
	e.followPeers()

	for {
		select {
		case <-e.ctx.Done():
			return nil
		case <-dial.C:
			e.followPeers()
		case <-e.wake:
			e.followPeers()
		case <-maintain.C:
			e.release(e.ctx)
		}
	}
}

// Wake makes the engine dial the peers it does not follow now, rather
// than at the next interval.
func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Close ends every stream and waits for the engine's goroutines. The
// database must stay open until it returns.
func (e *Engine) Close() error {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()

	e.cancel()
	e.wg.Wait()

	return nil
}

// --- Following -------------------------------------------------------

func (e *Engine) followPeers() {
	peers, err := e.peers.Store().List(e.ctx)
	if err != nil {
		if e.ctx.Err() == nil {
			e.log.Warn("list peers", "err", err)
		}

		return
	}

	for _, p := range peers {
		if p.State() != peering.StatePaired || p.ProtocolVersion < MinProtocol {
			continue
		}

		e.mu.Lock()

		_, have := e.following[p.ID]
		if have || e.closed {
			e.mu.Unlock()

			continue
		}

		ctx, cancel := context.WithCancel(e.ctx)
		e.following[p.ID] = cancel
		e.wg.Add(1)

		e.mu.Unlock()

		go func() {
			defer e.wg.Done()
			defer func() {
				e.mu.Lock()
				delete(e.following, p.ID)
				e.mu.Unlock()
				cancel()
			}()

			e.follow(ctx, p)
		}()
	}
}

// follow follows one peer's rules on the first address that works, until
// the stream ends.
func (e *Engine) follow(ctx context.Context, p peering.Peer) {
	for _, addr := range p.DialOrder() {
		received, err := e.followAt(ctx, p, addr)
		if ctx.Err() != nil {
			return
		}

		level := slog.LevelDebug
		if received {
			level = slog.LevelInfo
		}

		e.log.Log(ctx, level, "rule stream closed", "peer", p.ID, "address", addr, "err", err)

		if received || connect.CodeOf(err) == connect.CodeUnimplemented {
			return
		}
	}
}

// followAt follows a peer at one address. It reports whether anything was
// received, which means the address works.
func (e *Engine) followAt(ctx context.Context, p peering.Peer, addr string) (bool, error) {
	peer := p.ID
	hc := e.peers.StreamClient(peer)
	defer hc.CloseIdleConnections()

	client := peerv1connect.NewRuleSyncServiceClient(hc, peering.BaseURL(addr),
		connect.WithReadMaxBytes(peering.MaxMessageBytes))

	cur, err := e.cursor(ctx, peer)
	if err != nil {
		return false, err
	}

	st, err := client.Follow(ctx, &peerv1.FollowRequest{
		IndexId:  cur.indexID,
		AfterSeq: wireSeq(cur.seq),
	})
	if err != nil {
		return false, err //nolint:wrapcheck // a connect error, as is
	}

	defer func() { _ = st.Close() }()

	received := false

	for st.Receive() {
		received = true

		err := e.receive(ctx, client, p, st.Msg())
		if err != nil {
			return true, err
		}
	}

	return received, st.Err() //nolint:wrapcheck // a connect error, as is
}

// receive merges one batch from a followed peer, moves the cursor on and
// acknowledges it. What the peer's rows say about their owners is worth
// what the peer's tier makes it (decision BM): an agent machine's rows are
// the agent's.
func (e *Engine) receive(
	ctx context.Context, client peerv1connect.RuleSyncServiceClient, p peering.Peer,
	msg *peerv1.FollowResponse,
) error {
	peer := p.ID

	if e.opts.BeforeMerge != nil {
		e.opts.BeforeMerge(peer)
	}

	rows := make([]rules.Row, 0, len(msg.GetRules()))

	for _, r := range msg.GetRules() {
		rows = append(rows, rowFromProto(r))
	}

	if len(rows) > 0 {
		res, err := e.rules.Merge(ctx, peer, p.Trusted, rows)
		if err != nil {
			return fmt.Errorf("merge rules: %w", err)
		}

		e.log.Debug("merged rules", "peer", peer, "rows", len(rows),
			"applied", res.Applied, "merged", res.Merged, "skipped", res.Skipped,
			"refused", res.Refused)
	}

	upTo := int64(min(msg.GetUpToSeq(), math.MaxInt64))

	err := e.setCursor(ctx, peer, msg.GetIndexId(), upTo)
	if err != nil {
		return err
	}

	// How far this machine's own rules have got, the merged rows
	// included: the peer keeps its tombstones until it has received them.
	own, err := e.rules.MaxSeq(ctx)
	if err != nil {
		return fmt.Errorf("read own rule sequence: %w", err)
	}

	_, err = client.Ack(ctx, &peerv1.AckRequest{
		IndexId: msg.GetIndexId(), Seq: wireSeq(upTo),
		OwnIndexId: e.indexID, OwnSeq: wireSeq(own),
	})
	if err != nil {
		return fmt.Errorf("acknowledge rules: %w", err)
	}

	// The cursor moved on: an acknowledgement waiting for it may count now.
	e.release(ctx)

	return nil
}

type cursor struct {
	indexID string
	seq     int64
}

func (e *Engine) cursor(ctx context.Context, peer string) (cursor, error) {
	var c cursor

	err := e.db.QueryRowContext(ctx,
		`SELECT recv_index_id, recv_seq FROM rule_peer WHERE peer = ?`, peer,
	).Scan(&c.indexID, &c.seq)
	if errors.Is(err, sql.ErrNoRows) {
		return cursor{}, nil
	}

	if err != nil {
		return cursor{}, fmt.Errorf("read rule cursor: %w", err)
	}

	return c, nil
}

func (e *Engine) setCursor(ctx context.Context, peer, indexID string, seq int64) error {
	_, err := e.db.ExecContext(ctx, `
INSERT INTO rule_peer(peer, recv_index_id, recv_seq) VALUES (?, ?, ?)
ON CONFLICT(peer) DO UPDATE SET
       recv_index_id = excluded.recv_index_id, recv_seq = excluded.recv_seq`,
		peer, indexID, seq)
	if err != nil {
		return fmt.Errorf("write rule cursor: %w", err)
	}

	return nil
}

// --- Serving ---------------------------------------------------------

// Follow implements the peer API's RuleSyncService: a peer follows this
// machine's rules.
func (e *Engine) Follow(
	ctx context.Context, req *peerv1.FollowRequest,
	st *connect.ServerStream[peerv1.FollowResponse],
) error {
	caller, ok := peering.CallerFromContext(ctx)
	if !ok {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("no caller identity"))
	}

	ctx, done, ok := e.serve(ctx, caller.ID)
	if !ok {
		return connect.NewError(connect.CodeUnavailable, errors.New("shutting down"))
	}

	defer done()

	after := int64(min(req.GetAfterSeq(), math.MaxInt64))
	if req.GetIndexId() != e.indexID {
		after = 0
	}

	first := true

	for {
		// Taken before reading, so that a change committed while the
		// batch is sent is not missed.
		changed := e.rules.Changed()

		rows, upTo, more, err := e.rules.RowsAfter(ctx, after, batchSize)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			return connect.NewError(connect.CodeInternal, err)
		}

		if first || len(rows) > 0 {
			msg := peerv1.FollowResponse{
				IndexId: e.indexID,
				UpToSeq: wireSeq(upTo),
			}

			for _, r := range rows {
				msg.Rules = append(msg.Rules, rowToProto(r))
			}

			err := st.Send(&msg)
			if err != nil {
				return nil //nolint:nilerr // the peer went away
			}

			first = false
			after = upTo
		}

		if more {
			continue
		}

		select {
		case <-changed:
		case <-ctx.Done():
			return nil
		}
	}
}

// serve registers a stream from a peer, so that forgetting the peer ends
// it. The returned context ends with the request, the engine or the peer.
func (e *Engine) serve(ctx context.Context, peer string) (context.Context, func(), bool) {
	if !e.enter() {
		return nil, nil, false
	}

	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(e.ctx, cancel)
	key := new(int)

	e.mu.Lock()

	if e.serving[peer] == nil {
		e.serving[peer] = make(map[*int]context.CancelFunc)
	}

	e.serving[peer][key] = cancel

	e.mu.Unlock()

	return ctx, func() {
		e.mu.Lock()
		delete(e.serving[peer], key)

		if len(e.serving[peer]) == 0 {
			delete(e.serving, peer)
		}

		e.mu.Unlock()

		stop()
		cancel()
		e.wg.Done()
	}, true
}

// Ack implements the peer API's RuleSyncService: a peer has merged this
// machine's rules up to a sequence number.
func (e *Engine) Ack(ctx context.Context, req *peerv1.AckRequest) (*peerv1.AckResponse, error) {
	caller, ok := peering.CallerFromContext(ctx)
	if !ok {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no caller identity"))
	}

	if req.GetIndexId() != e.indexID {
		// An acknowledgement of an index this machine no longer has.
		return &peerv1.AckResponse{}, nil
	}

	seq := int64(min(req.GetSeq(), math.MaxInt64))
	ownSeq := int64(min(req.GetOwnSeq(), math.MaxInt64))

	// An acknowledgement already held that has become safe counts before
	// it is replaced by this one, which may have to wait.
	err := e.promote(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	_, err = e.db.ExecContext(ctx, `
INSERT INTO rule_peer(peer, ack_index_id, ack_seq, ack_peer_index_id, ack_peer_seq)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(peer) DO UPDATE SET
       release_seq = CASE WHEN ack_index_id = excluded.ack_index_id
                          THEN release_seq ELSE 0 END,
       ack_seq = CASE WHEN ack_index_id = excluded.ack_index_id
                      THEN max(ack_seq, excluded.ack_seq)
                      ELSE excluded.ack_seq END,
       ack_index_id = excluded.ack_index_id,
       ack_peer_index_id = excluded.ack_peer_index_id,
       ack_peer_seq = excluded.ack_peer_seq`,
		caller.ID, e.indexID, seq, req.GetOwnIndexId(), ownSeq)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal,
			fmt.Errorf("record acknowledgement: %w", err))
	}

	e.release(ctx)

	return &peerv1.AckResponse{}, nil
}

// promote makes the peers' acknowledgements count for releasing
// tombstones once this machine has received each peer's own rules as far
// as the peer had got when it acknowledged. Until then the peer may still
// send an older version of a rule, merged from this machine before it was
// deleted, and without the tombstone it would come back as a new rule.
// An acknowledgement that does not say how far the peer had got counts at
// once.
func (e *Engine) promote(ctx context.Context) error {
	_, err := e.db.ExecContext(ctx, `
UPDATE rule_peer SET release_seq = ack_seq
WHERE ack_index_id = ? AND ack_seq > release_seq
  AND (ack_peer_seq = 0
       OR (recv_index_id = ack_peer_index_id AND recv_seq >= ack_peer_seq))`,
		e.indexID)
	if err != nil {
		return fmt.Errorf("count acknowledgements: %w", err)
	}

	return nil
}

// release drops the tombstones every paired peer has acknowledged, and
// whose rows this machine has received since (see promote).
func (e *Engine) release(ctx context.Context) {
	err := e.promote(ctx)

	var through int64
	if err == nil {
		through, err = e.acknowledged(ctx)
	}

	if err == nil {
		var n int64

		n, err = e.rules.ReleaseTombstones(ctx, through)
		if n > 0 {
			e.log.Debug("released rule tombstones", "rules", n)
		}
	}

	if err != nil && ctx.Err() == nil {
		e.log.Warn("release rule tombstones", "err", err)
	}
}

// acknowledged is the sequence number up to which every paired peer has
// merged this machine's rules, and sent back what it merged.
func (e *Engine) acknowledged(ctx context.Context) (int64, error) {
	var (
		through sql.NullInt64
		n       int
	)

	err := e.db.QueryRowContext(ctx, `
SELECT min(CASE WHEN r.ack_index_id = ? THEN r.release_seq ELSE 0 END), count(*)
FROM peer p LEFT JOIN rule_peer r ON r.peer = p.id
WHERE p.approved = 1 AND p.approved_by_peer = 1`, e.indexID).Scan(&through, &n)
	if err != nil {
		return 0, fmt.Errorf("read acknowledgements: %w", err)
	}

	if n == 0 {
		// No peer waits for anything.
		return math.MaxInt64, nil
	}

	return through.Int64, nil
}

// peerForgotten ends the streams with a peer that was forgotten. Its
// acknowledgements went with its peer row, which may release tombstones.
func (e *Engine) peerForgotten(id string) {
	e.mu.Lock()

	if cancel, ok := e.following[id]; ok {
		cancel()
	}

	for _, cancel := range e.serving[id] {
		cancel()
	}

	e.mu.Unlock()

	if e.enter() {
		go func() {
			defer e.wg.Done()

			e.release(e.ctx)
		}()
	}
}

// --- Conversion ------------------------------------------------------

func rowToProto(r rules.Row) *peerv1.RuleRow {
	return &peerv1.RuleRow{
		Id:         r.ID,
		Kind:       string(r.Kind),
		Tier:       string(r.Scope.Tier),
		FolderId:   r.Scope.FolderID,
		Project:    r.Scope.Project,
		Position:   r.Position,
		Pattern:    r.Pattern,
		Deleted:    r.Deleted,
		Version:    r.Version,
		ModifiedNs: r.ModifiedNS,
		ModifiedBy: r.ModifiedBy,
		Owner:      string(r.Owner),
		Seq:        uint64(r.Seq), //nolint:gosec // never negative
	}
}

func rowFromProto(p *peerv1.RuleRow) rules.Row {
	return rules.Row{
		ID:   p.GetId(),
		Kind: rules.Kind(p.GetKind()),
		Scope: rules.Scope{
			Tier:     rules.Tier(p.GetTier()),
			FolderID: p.GetFolderId(),
			Project:  p.GetProject(),
		},
		Position:   p.GetPosition(),
		Pattern:    p.GetPattern(),
		Created:    time.Now().UTC(),
		Deleted:    p.GetDeleted(),
		Version:    rules.Version(p.GetVersion()),
		ModifiedNS: p.GetModifiedNs(),
		ModifiedBy: p.GetModifiedBy(),
		Owner:      rules.Owner(p.GetOwner()),
	}
}

// wireSeq converts a stored sequence number to its wire form. Sequence
// numbers are never negative; one that were would read as the start.
func wireSeq(seq int64) uint64 {
	if seq < 0 {
		return 0
	}

	return uint64(seq)
}

// Position is this machine's rule index and how far it goes: what a peer
// that follows it must have reached to have every rule this machine has.
func (e *Engine) Position(ctx context.Context) (string, int64, error) {
	seq, err := e.rules.MaxSeq(ctx)
	if err != nil {
		return "", 0, err //nolint:wrapcheck // already descriptive
	}

	return e.indexID, seq, nil
}

// Reached reports whether this machine has followed a peer's rules up to a
// position the peer gave (Position). A position in an index the peer no
// longer has is taken as reached once this machine follows the new one:
// the peer starts it from the beginning.
func (e *Engine) Reached(ctx context.Context, peer, indexID string, seq int64) (bool, error) {
	if indexID == "" {
		return true, nil
	}

	c, err := e.cursor(ctx, peer)
	if err != nil {
		return false, err
	}

	if c.indexID != indexID {
		return false, nil
	}

	return c.seq >= seq, nil
}
