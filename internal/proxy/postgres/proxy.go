package postgres

import (
	"bufio"
	"context"
	crand "crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const (
	DefaultMaxEvents    = 10_000
	DefaultHoldTimeout  = 10 * time.Second
	MaxRules            = 100
	MaxDelayDuration    = 60 * time.Second
	maxStartupRoundTrip = 4
	preAuthReadTimeout  = 10 * time.Second
	maxSessionState     = 1024
)

// TriggerEvent matches the JSON contract consumed by internal/faults.Controller.
type TriggerEvent struct {
	TriggerID string       `json:"trigger_id"`
	Rule      FaultRule    `json:"rule"`
	Event     domain.Event `json:"event"`
}

type pendingHold struct {
	event     TriggerEvent
	releaseCh chan bool
}

// FaultRule configures a protocol-boundary fault on PostgreSQL traffic.
type FaultRule struct {
	ID          string  `json:"id,omitempty"`
	Component   string  `json:"component,omitempty"`
	Event       string  `json:"event"`
	Action      string  `json:"action"`
	Occurrence  int     `json:"occurrence"`
	Delay       string  `json:"delay,omitempty"`
	HoldTimeout string  `json:"hold_timeout,omitempty"`
	Probability float64 `json:"probability,omitempty"`
}

// Validate checks fault event/action enums and bounded durations.
func (r *FaultRule) Validate() error {
	switch r.Event {
	case "before_begin", "after_write_before_commit", "before_commit", "after_commit_before_ack":
	default:
		return fmt.Errorf("unsupported postgres proxy event %q", r.Event)
	}
	switch r.Action {
	case "close_connection", "drop_response", "delay_response", "notify_only", "hold_for_trigger":
	default:
		return fmt.Errorf("unsupported postgres proxy action %q", r.Action)
	}
	if r.Occurrence <= 0 {
		return errors.New("occurrence must be >= 1")
	}
	if r.Action == "delay_response" {
		d, err := time.ParseDuration(r.Delay)
		if err != nil || d <= 0 || d > MaxDelayDuration {
			return fmt.Errorf("delay must be in (0, %s], got %q", MaxDelayDuration, r.Delay)
		}
	}
	if r.Action == "hold_for_trigger" && r.HoldTimeout != "" {
		d, err := time.ParseDuration(r.HoldTimeout)
		if err != nil || d <= 0 || d > MaxDelayDuration {
			return fmt.Errorf("hold_timeout must be in (0, %s], got %q", MaxDelayDuration, r.HoldTimeout)
		}
	}
	if math.IsNaN(r.Probability) || r.Probability < 0 || r.Probability > 1 {
		return fmt.Errorf("probability must be in [0, 1], got %v", r.Probability)
	}
	return nil
}

// Stats summarizes PostgreSQL proxy activity without exposing secrets.
type Stats struct {
	Connections      int `json:"connections"`
	CancelRequests   int `json:"cancel_requests"`
	CommitsObserved  int `json:"commits_observed"`
	RollbacksSeen    int `json:"rollbacks_seen"`
	TriggeredFaults  int `json:"triggered_faults"`
	UnsupportedModes int `json:"unsupported_modes"`
	DroppedEvents    int `json:"dropped_events"`
}

// Options configures a fault-injecting PostgreSQL 18 (Protocol 3.0 & 3.2) wire proxy.
type Options struct {
	RunID           string
	Component       string
	UpstreamAddr    string
	Seed            int64
	MaxStartupBytes int
	MaxMessageBytes int
	MaxEvents       int
	ControlToken    string
	StartDisarmed   bool
	Rules           []FaultRule
	Interleave      *InterleavePlan
	StartTime       time.Time
}

type ruleState struct {
	rule    FaultRule
	hits    int
	matched bool
	rng     *mrand.Rand
}

type activeTurn struct {
	ctrl       *InterleaveController
	slot       int
	step       int
	generation uint64
	kind       StmtKind
}

type pendingCmd struct {
	mode      string // "simple" or "extended"
	syncEpoch uint64
	batchID   uint64
	kind      StmtKind
	chain     bool
	turn      *activeTurn
}

type pendingMetaOp struct {
	opType     byte // 'P', 'B', or 'C'
	syncEpoch  uint64
	objectType byte // 'S' or 'P' for Close ('C')
	name       string
	stmts      []StmtInfo
	sqlText    string
}

type session struct {
	id         string
	numID      uint64
	clientConn net.Conn
	upConn     net.Conn
	ctx        context.Context
	cancel     context.CancelFunc
	closeOnce  sync.Once

	mu               sync.Mutex
	startupDone      bool
	txStatus         byte
	nextBatchID      uint64
	sendSyncEpoch    uint64
	recvSyncEpoch    uint64
	inErrorEpoch     map[uint64]bool
	preparedStmts    map[string][]StmtInfo
	preparedStmtSQLs map[string]string
	portals          map[string][]StmtInfo
	portalSQLs       map[string]string
	pendingOps       []pendingMetaOp
	execFIFO         []pendingCmd
	simpleTurn       *activeTurn
}

func newSession(parent context.Context, id string, numID uint64, clientConn, upConn net.Conn) *session {
	ctx, cancel := context.WithCancel(parent)
	return &session{
		id:               id,
		numID:            numID,
		clientConn:       clientConn,
		upConn:           upConn,
		ctx:              ctx,
		cancel:           cancel,
		txStatus:         'I',
		inErrorEpoch:     make(map[uint64]bool),
		preparedStmts:    make(map[string][]StmtInfo),
		preparedStmtSQLs: make(map[string]string),
		portals:          make(map[string][]StmtInfo),
		portalSQLs:       make(map[string]string),
	}
}

func (s *session) effectiveInTxLocked() bool {
	inTx := s.txStatus == 'T'
	for _, cmd := range s.execFIFO {
		if s.inErrorEpoch[cmd.syncEpoch] {
			continue
		}
		switch cmd.kind {
		case StmtBegin:
			inTx = true
		case StmtCommit, StmtRollback:
			if !cmd.chain {
				inTx = false
			}
		}
	}
	return inTx
}

func (s *session) effectiveStmtLocked(name string) ([]StmtInfo, string) {
	for i := len(s.pendingOps) - 1; i >= 0; i-- {
		op := s.pendingOps[i]
		if s.inErrorEpoch[op.syncEpoch] {
			continue
		}
		if op.opType == 'C' && op.objectType == 'S' && op.name == name {
			return nil, ""
		}
		if op.opType == 'P' && op.name == name {
			return op.stmts, op.sqlText
		}
	}
	return s.preparedStmts[name], s.preparedStmtSQLs[name]
}

func (s *session) effectivePortalLocked(name string) ([]StmtInfo, string) {
	for i := len(s.pendingOps) - 1; i >= 0; i-- {
		op := s.pendingOps[i]
		if s.inErrorEpoch[op.syncEpoch] {
			continue
		}
		if op.opType == 'C' && op.objectType == 'P' && op.name == name {
			return nil, ""
		}
		if op.opType == 'B' && op.name == name {
			return op.stmts, op.sqlText
		}
	}
	return s.portals[name], s.portalSQLs[name]
}

func (s *session) popPendingOpLocked(opType byte) (pendingMetaOp, bool) {
	for i, op := range s.pendingOps {
		if op.opType == opType {
			s.pendingOps = append(s.pendingOps[:i], s.pendingOps[i+1:]...)
			return op, true
		}
	}
	return pendingMetaOp{}, false
}

func (s *session) dropEpochOpsLocked(epoch uint64, upTo bool) {
	kept := s.pendingOps[:0]
	for _, op := range s.pendingOps {
		if (upTo && op.syncEpoch <= epoch) || (!upTo && op.syncEpoch == epoch) {
			continue
		}
		kept = append(kept, op)
	}
	s.pendingOps = kept
}

// Proxy transparently forwards PostgreSQL v3.0/v3.2 wire traffic while observing transaction
// boundaries and injecting configured protocol faults.
type Proxy struct {
	runID           string
	component       string
	upstreamAddr    string
	maxStartupBytes int
	maxMessageBytes int
	maxEvents       int
	controlToken    string
	startTime       time.Time
	armed           atomic.Bool

	ctx    context.Context
	cancel context.CancelFunc
	sessWG sync.WaitGroup

	mu          sync.Mutex
	rules       []*ruleState
	events      []domain.Event
	seq         uint64
	connCounter uint64
	activeConns map[net.Conn]struct{}
	stats       Stats

	trigMu     sync.Mutex
	pending    []*pendingHold
	triggerSig chan struct{}

	interleaveMu sync.Mutex
	interleave   atomic.Pointer[InterleaveController]
}

// New validates options and builds a PostgreSQL wire proxy.
func New(opts Options) (*Proxy, error) {
	if strings.TrimSpace(opts.UpstreamAddr) == "" {
		return nil, errors.New("UpstreamAddr is required")
	}
	if len(opts.Rules) > MaxRules {
		return nil, fmt.Errorf("too many fault rules (%d > %d)", len(opts.Rules), MaxRules)
	}
	comp := opts.Component
	if comp == "" {
		comp = "postgres_proxy"
	}
	maxStartup := opts.MaxStartupBytes
	if maxStartup <= 0 {
		maxStartup = DefaultMaxStartupBytes
	}
	maxMsg := opts.MaxMessageBytes
	if maxMsg <= 0 {
		maxMsg = DefaultMaxMessageBytes
	}
	maxEv := opts.MaxEvents
	if maxEv <= 0 {
		maxEv = DefaultMaxEvents
	}
	st := opts.StartTime
	if st.IsZero() {
		st = time.Now()
	}

	rStates := make([]*ruleState, len(opts.Rules))
	for i, r := range opts.Rules {
		if err := r.Validate(); err != nil {
			return nil, fmt.Errorf("invalid rule %d (%q): %w", i, r.ID, err)
		}
		if r.Component == "" {
			r.Component = comp
		}
		seed := opts.Seed + int64(i+1)*7919
		rStates[i] = &ruleState{
			rule: r,
			rng:  mrand.New(mrand.NewPCG(uint64(seed), uint64(seed)^0x9e3779b97f4a7c15)),
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	p := &Proxy{
		runID:           opts.RunID,
		component:       comp,
		upstreamAddr:    opts.UpstreamAddr,
		maxStartupBytes: maxStartup,
		maxMessageBytes: maxMsg,
		maxEvents:       maxEv,
		controlToken:    opts.ControlToken,
		startTime:       st,
		ctx:             ctx,
		cancel:          cancel,
		rules:           rStates,
		activeConns:     make(map[net.Conn]struct{}),
		triggerSig:      make(chan struct{}, 1),
	}
	if opts.Interleave != nil {
		ctrl, err := NewInterleaveController(opts.Interleave)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("invalid interleave plan: %w", err)
		}
		p.interleave.Store(ctrl)
	}
	p.armed.Store(!opts.StartDisarmed)
	return p, nil
}

// Arm enables fault-rule matching for subsequent protocol events.
func (p *Proxy) Arm() { p.armed.Store(true) }

// Disarm pauses fault-rule matching while keeping observation and forwarding active.
func (p *Proxy) Disarm() { p.armed.Store(false) }

// Serve accepts client connections on ln until Shutdown or ln close.
func (p *Proxy) Serve(ln net.Listener) error {
	const maxConcurrentConns = 128
	sem := make(chan struct{}, maxConcurrentConns)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if p.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		select {
		case sem <- struct{}{}:
		default:
			_ = conn.Close()
			p.recordEvent("connection_limit_reached", "", map[string]any{"max_conns": maxConcurrentConns})
			continue
		}
		p.mu.Lock()
		p.connCounter++
		numID := p.connCounter
		connID := fmt.Sprintf("pg-%d", numID)
		p.stats.Connections++
		p.activeConns[conn] = struct{}{}
		p.mu.Unlock()

		p.sessWG.Add(1)
		go func(c net.Conn, id string, nid uint64) {
			defer func() { <-sem }()
			defer p.sessWG.Done()
			defer p.untrackConn(c)
			p.handleConnection(c, id, nid)
		}(conn, connID, numID)
	}
}

// Shutdown cancels pending holds, closes active sockets, and waits for sessions to drain.
func (p *Proxy) Shutdown(ctx context.Context) error {
	p.cancel()
	p.mu.Lock()
	conns := make([]net.Conn, 0, len(p.activeConns))
	for c := range p.activeConns {
		conns = append(conns, c)
	}
	p.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}

	p.trigMu.Lock()
	for _, h := range p.pending {
		select {
		case h.releaseCh <- true:
		default:
		}
	}
	p.pending = nil
	p.trigMu.Unlock()

	if ctrl := p.interleave.Load(); ctrl != nil {
		ctrl.broadcast()
	}

	done := make(chan struct{})
	go func() {
		p.sessWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Proxy) untrackConn(c net.Conn) {
	p.mu.Lock()
	delete(p.activeConns, c)
	p.mu.Unlock()
	_ = c.Close()
}

func (p *Proxy) handleConnection(clientConn net.Conn, connID string, numID uint64) {
	cbr := bufio.NewReader(clientConn)
	_ = clientConn.SetReadDeadline(time.Now().Add(preAuthReadTimeout))

	var startup StartupFrame
	var err error
	for round := 0; round < maxStartupRoundTrip; round++ {
		startup, err = ReadStartupFrame(cbr, p.maxStartupBytes)
		if err != nil {
			if !errors.Is(err, io.EOF) && p.ctx.Err() == nil {
				p.recordEvent("startup_read_error", connID, map[string]any{"conn_id": connID, "error": telemetry.SafeError(err)})
			}
			return
		}
		switch startup.Code {
		case SSLRequestCode:
			if len(startup.Raw) != 8 {
				p.recordEvent("malformed_message", connID, map[string]any{"conn_id": connID, "type": "SSLRequest", "len": len(startup.Raw)})
				return
			}
			if err := WriteAll(clientConn, []byte{'N'}); err != nil {
				return
			}
			p.recordEvent("ssl_request_declined", connID, map[string]any{"conn_id": connID})
		case GSSEncRequestCode:
			if len(startup.Raw) != 8 {
				p.recordEvent("malformed_message", connID, map[string]any{"conn_id": connID, "type": "GSSEncRequest", "len": len(startup.Raw)})
				return
			}
			if err := WriteAll(clientConn, []byte{'N'}); err != nil {
				return
			}
			p.recordEvent("gss_request_declined", connID, map[string]any{"conn_id": connID})
		case CancelRequestCode:
			p.forwardCancelRequest(connID, startup)
			return
		case pgproto3.ProtocolVersion30, pgproto3.ProtocolVersion32:
			goto dialUpstream
		default:
			p.mu.Lock()
			p.stats.UnsupportedModes++
			p.mu.Unlock()
			p.recordEvent("unsupported_protocol_mode", connID, map[string]any{"conn_id": connID, "startup_code": startup.Code})
			return
		}
	}
	p.recordEvent("startup_negotiation_exceeded", connID, map[string]any{"conn_id": connID})
	return

dialUpstream:
	if p.ctx.Err() != nil {
		return
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	upConn, err := dialer.DialContext(p.ctx, "tcp", p.upstreamAddr)
	if err != nil {
		p.recordEvent("upstream_dial_failed", connID, map[string]any{"conn_id": connID, "error": telemetry.SafeError(err)})
		return
	}
	p.mu.Lock()
	if p.ctx.Err() != nil {
		p.mu.Unlock()
		_ = upConn.Close()
		return
	}
	p.activeConns[upConn] = struct{}{}
	p.mu.Unlock()
	defer p.untrackConn(upConn)

	// Extract only allowlisted non-secret startup metadata.
	var sm pgproto3.StartupMessage
	meta := map[string]any{"conn_id": connID, "protocol_version": startup.Code}
	if err := sm.Decode(startup.Raw[4:]); err == nil {
		for _, k := range []string{"user", "database", "application_name"} {
			if v, ok := sm.Parameters[k]; ok {
				meta[k] = telemetry.RedactDSN(v)
			}
		}
	}
	p.recordEvent("connection_opened", connID, meta)

	if err := WriteAll(upConn, startup.Raw); err != nil {
		return
	}
	_ = clientConn.SetReadDeadline(time.Time{})

	sess := newSession(p.ctx, connID, numID, clientConn, upConn)
	if ctrl := p.interleave.Load(); ctrl != nil && ctrl.IsArmed() {
		_, _ = ctrl.RegisterSession(sess.numID)
	}
	defer func() {
		if ctrl := p.interleave.Load(); ctrl != nil {
			ctrl.UnregisterSession(sess.numID)
		}
	}()
	closeBoth := func(resetClient bool) {
		sess.closeOnce.Do(func() {
			sess.cancel()
			if resetClient {
				setLingerZero(clientConn)
			}
			_ = clientConn.Close()
			_ = upConn.Close()
		})
	}

	var dirWG sync.WaitGroup
	dirWG.Add(2)
	go func() {
		defer dirWG.Done()
		reset := p.pumpClientToServer(sess, cbr)
		closeBoth(reset)
	}()
	go func() {
		defer dirWG.Done()
		reset := p.pumpServerToClient(sess, bufio.NewReader(upConn))
		closeBoth(reset)
	}()
	dirWG.Wait()
	p.recordEvent("connection_closed", connID, map[string]any{"conn_id": connID})
}

func (p *Proxy) forwardCancelRequest(connID string, startup StartupFrame) {
	if len(startup.Raw) < 16 || len(startup.Raw) > 268 {
		p.recordEvent("invalid_cancel_request", connID, map[string]any{"conn_id": connID, "len": len(startup.Raw)})
		return
	}
	var cr pgproto3.CancelRequest
	if err := cr.Decode(startup.Raw[4:]); err != nil {
		p.recordEvent("invalid_cancel_request", connID, map[string]any{"conn_id": connID, "len": len(startup.Raw)})
		return
	}
	// Never emit SecretKey bytes or hex.
	meta := map[string]any{
		"conn_id":    connID,
		"process_id": cr.ProcessID,
		"key_bytes":  len(cr.SecretKey),
	}
	p.mu.Lock()
	p.stats.CancelRequests++
	p.mu.Unlock()
	p.recordEvent("cancel_request", connID, meta)

	dialer := net.Dialer{Timeout: 5 * time.Second}
	upConn, err := dialer.DialContext(p.ctx, "tcp", p.upstreamAddr)
	if err != nil {
		return
	}
	defer upConn.Close()
	_ = upConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_ = WriteAll(upConn, startup.Raw)
}

func (p *Proxy) pumpClientToServer(sess *session, r *bufio.Reader) (resetClient bool) {
	for {
		f, err := ReadTypedFrame(r, p.maxMessageBytes)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && p.ctx.Err() == nil {
				p.recordEvent("client_frame_error", sess.id, map[string]any{"conn_id": sess.id, "error": telemetry.SafeError(err)})
			}
			return false
		}

		switch f.Type {
		case 'p':
			// Authentication / password / SASL message: forward verbatim without logging or inspecting payload.
			if err := WriteAll(sess.upConn, f.Raw); err != nil {
				return false
			}
			continue
		case 'F':
			p.mu.Lock()
			p.stats.UnsupportedModes++
			p.mu.Unlock()
			p.recordEvent("unsupported_protocol_mode", sess.id, map[string]any{"conn_id": sess.id, "mode": "function_call"})
			return true
		case 'Q':
			var q pgproto3.Query
			if err := q.Decode(f.Body); err != nil {
				p.recordEvent("malformed_message", sess.id, map[string]any{"conn_id": sess.id, "type": "Query"})
				return true
			}
			infos := ClassifySQLDetailed(q.String)
			if drop, reset := p.checkClientBoundary(sess, infos, true); drop {
				return reset
			}
			turn, drop, reset := p.interleaveGate(sess, infos, q.String)
			if drop {
				return reset
			}
			sess.mu.Lock()
			if len(sess.execFIFO)+len(infos) > maxSessionState {
				sess.mu.Unlock()
				if turn != nil {
					turn.ctrl.abortTurn(turn.slot, turn.step, turn.generation)
				}
				p.recordEvent("session_state_limit_reached", sess.id, map[string]any{"conn_id": sess.id, "limit": maxSessionState, "structure": "exec_fifo"})
				return true
			}
			sess.nextBatchID++
			bid := sess.nextBatchID
			epoch := sess.sendSyncEpoch
			for _, info := range infos {
				sess.execFIFO = append(sess.execFIFO, pendingCmd{
					mode:      "simple",
					syncEpoch: epoch,
					batchID:   bid,
					kind:      info.Kind,
					chain:     info.Chain,
				})
			}
			sess.simpleTurn = turn
			sess.sendSyncEpoch++
			sess.mu.Unlock()
			if err := WriteAll(sess.upConn, f.Raw); err != nil {
				if turn != nil {
					sess.mu.Lock()
					if sess.simpleTurn == turn {
						sess.simpleTurn = nil
					}
					sess.mu.Unlock()
					turn.ctrl.abortTurn(turn.slot, turn.step, turn.generation)
				}
				return false
			}
			continue
		case 'P':
			var parse pgproto3.Parse
			if err := parse.Decode(f.Body); err != nil {
				p.recordEvent("malformed_message", sess.id, map[string]any{"conn_id": sess.id, "type": "Parse"})
				return true
			}
			infos := ClassifySQLDetailed(parse.Query)
			sqlText := ""
			if p.interleave.Load() != nil {
				sqlText = parse.Query
			}
			sess.mu.Lock()
			if !sess.inErrorEpoch[sess.sendSyncEpoch] {
				if len(sess.pendingOps) >= maxSessionState {
					sess.mu.Unlock()
					p.recordEvent("session_state_limit_reached", sess.id, map[string]any{"conn_id": sess.id, "limit": maxSessionState, "structure": "pending_ops"})
					return true
				}
				sess.pendingOps = append(sess.pendingOps, pendingMetaOp{
					opType:    'P',
					syncEpoch: sess.sendSyncEpoch,
					name:      parse.Name,
					stmts:     infos,
					sqlText:   sqlText,
				})
			}
			sess.mu.Unlock()
		case 'B':
			var bind pgproto3.Bind
			if err := bind.Decode(f.Body); err != nil {
				p.recordEvent("malformed_message", sess.id, map[string]any{"conn_id": sess.id, "type": "Bind"})
				return true
			}
			sess.mu.Lock()
			if !sess.inErrorEpoch[sess.sendSyncEpoch] {
				if len(sess.pendingOps) >= maxSessionState {
					sess.mu.Unlock()
					p.recordEvent("session_state_limit_reached", sess.id, map[string]any{"conn_id": sess.id, "limit": maxSessionState, "structure": "pending_ops"})
					return true
				}
				src, srcSQL := sess.effectiveStmtLocked(bind.PreparedStatement)
				cp := make([]StmtInfo, len(src))
				copy(cp, src)
				sess.pendingOps = append(sess.pendingOps, pendingMetaOp{
					opType:    'B',
					syncEpoch: sess.sendSyncEpoch,
					name:      bind.DestinationPortal,
					stmts:     cp,
					sqlText:   srcSQL,
				})
			}
			sess.mu.Unlock()
		case 'C':
			var cl pgproto3.Close
			if err := cl.Decode(f.Body); err != nil {
				p.recordEvent("malformed_message", sess.id, map[string]any{"conn_id": sess.id, "type": "Close"})
				return true
			}
			sess.mu.Lock()
			if !sess.inErrorEpoch[sess.sendSyncEpoch] {
				if len(sess.pendingOps) >= maxSessionState {
					sess.mu.Unlock()
					p.recordEvent("session_state_limit_reached", sess.id, map[string]any{"conn_id": sess.id, "limit": maxSessionState, "structure": "pending_ops"})
					return true
				}
				sess.pendingOps = append(sess.pendingOps, pendingMetaOp{
					opType:     'C',
					syncEpoch:  sess.sendSyncEpoch,
					objectType: cl.ObjectType,
					name:       cl.Name,
				})
			}
			sess.mu.Unlock()
		case 'E':
			var exec pgproto3.Execute
			if err := exec.Decode(f.Body); err != nil {
				p.recordEvent("malformed_message", sess.id, map[string]any{"conn_id": sess.id, "type": "Execute"})
				return true
			}
			sess.mu.Lock()
			epoch := sess.sendSyncEpoch
			errActive := sess.inErrorEpoch[epoch]
			var infos []StmtInfo
			var portalSQL string
			if !errActive {
				src, srcSQL := sess.effectivePortalLocked(exec.Portal)
				infos = make([]StmtInfo, len(src))
				copy(infos, src)
				portalSQL = srcSQL
			}
			sess.mu.Unlock()

			if !errActive {
				if drop, reset := p.checkClientBoundary(sess, infos, false); drop {
					return reset
				}
				turn, drop, reset := p.interleaveGate(sess, infos, portalSQL)
				if drop {
					return reset
				}
				info := StmtInfo{Kind: StmtOther}
				if len(infos) > 0 {
					info = infos[0]
				}
				sess.mu.Lock()
				abortTurn := false
				if !sess.inErrorEpoch[epoch] {
					if len(sess.execFIFO) >= maxSessionState {
						sess.mu.Unlock()
						if turn != nil {
							turn.ctrl.abortTurn(turn.slot, turn.step, turn.generation)
						}
						p.recordEvent("session_state_limit_reached", sess.id, map[string]any{"conn_id": sess.id, "limit": maxSessionState, "structure": "exec_fifo"})
						return true
					}
					sess.execFIFO = append(sess.execFIFO, pendingCmd{
						mode:      "extended",
						syncEpoch: epoch,
						kind:      info.Kind,
						chain:     info.Chain,
						turn:      turn,
					})
				} else if turn != nil {
					abortTurn = true
				}
				sess.mu.Unlock()
				if abortTurn {
					turn.ctrl.abortTurn(turn.slot, turn.step, turn.generation)
					turn = nil
				}
				if err := WriteAll(sess.upConn, f.Raw); err != nil {
					if turn != nil {
						turn.ctrl.abortTurn(turn.slot, turn.step, turn.generation)
					}
					return false
				}
				continue
			}
		case 'S':
			sess.mu.Lock()
			sess.sendSyncEpoch++
			sess.mu.Unlock()
		}

		if err := WriteAll(sess.upConn, f.Raw); err != nil {
			return false
		}
	}
}

func (p *Proxy) pumpServerToClient(sess *session, r *bufio.Reader) (resetClient bool) {
	for {
		f, err := ReadTypedFrame(r, p.maxMessageBytes)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && p.ctx.Err() == nil {
				p.recordEvent("server_frame_error", sess.id, map[string]any{"conn_id": sess.id, "error": telemetry.SafeError(err)})
			}
			return false
		}

		switch f.Type {
		case 'R':
			// Auth response: forward verbatim with zero payload logging.
			if err := WriteAll(sess.clientConn, f.Raw); err != nil {
				return false
			}
			continue
		case 'G', 'H', 'W':
			mode := map[byte]string{'G': "copy_in", 'H': "copy_out", 'W': "copy_both"}[f.Type]
			p.mu.Lock()
			p.stats.UnsupportedModes++
			p.mu.Unlock()
			p.recordEvent("unsupported_protocol_mode", sess.id, map[string]any{"conn_id": sess.id, "mode": mode})
			return true
		case 'K':
			var bkd pgproto3.BackendKeyData
			if err := bkd.Decode(f.Body); err == nil {
				p.recordEvent("backend_key_received", sess.id, map[string]any{
					"conn_id":    sess.id,
					"process_id": bkd.ProcessID,
					"key_bytes":  len(bkd.SecretKey),
				})
			}
		case '1':
			sess.mu.Lock()
			if op, ok := sess.popPendingOpLocked('P'); ok {
				if _, exists := sess.preparedStmts[op.name]; !exists && len(sess.preparedStmts) >= maxSessionState {
					sess.mu.Unlock()
					p.recordEvent("session_state_limit_reached", sess.id, map[string]any{"conn_id": sess.id, "limit": maxSessionState, "structure": "prepared_stmts"})
					return true
				}
				sess.preparedStmts[op.name] = op.stmts
				if op.sqlText != "" {
					sess.preparedStmtSQLs[op.name] = op.sqlText
				} else {
					delete(sess.preparedStmtSQLs, op.name)
				}
			}
			sess.mu.Unlock()
		case '2':
			sess.mu.Lock()
			if op, ok := sess.popPendingOpLocked('B'); ok {
				if _, exists := sess.portals[op.name]; !exists && len(sess.portals) >= maxSessionState {
					sess.mu.Unlock()
					p.recordEvent("session_state_limit_reached", sess.id, map[string]any{"conn_id": sess.id, "limit": maxSessionState, "structure": "portals"})
					return true
				}
				sess.portals[op.name] = op.stmts
				if op.sqlText != "" {
					sess.portalSQLs[op.name] = op.sqlText
				} else {
					delete(sess.portalSQLs, op.name)
				}
			}
			sess.mu.Unlock()
		case '3':
			sess.mu.Lock()
			if op, ok := sess.popPendingOpLocked('C'); ok {
				switch op.objectType {
				case 'S':
					delete(sess.preparedStmts, op.name)
					delete(sess.preparedStmtSQLs, op.name)
				case 'P':
					delete(sess.portals, op.name)
					delete(sess.portalSQLs, op.name)
				}
			}
			sess.mu.Unlock()
		case 'I', 's':
			// EmptyQueryResponse ('I') and PortalSuspended ('s') complete one pending Execute in the active epoch.
			var doneTurn *activeTurn
			sess.mu.Lock()
			if len(sess.execFIFO) > 0 && sess.execFIFO[0].syncEpoch == sess.recvSyncEpoch {
				doneTurn = sess.execFIFO[0].turn
				sess.execFIFO = sess.execFIFO[1:]
			}
			sess.mu.Unlock()
			p.completeInterleaveTurn(sess.id, doneTurn)
		case 'C':
			var cc pgproto3.CommandComplete
			tag := ""
			if err := cc.Decode(f.Body); err == nil {
				tag = string(cc.CommandTag)
			}
			tagKind := ClassifyCommandTag(tag)

			sess.mu.Lock()
			var queued pendingCmd
			hasQueued := false
			if len(sess.execFIFO) > 0 && sess.execFIFO[0].syncEpoch == sess.recvSyncEpoch {
				queued = sess.execFIFO[0]
				sess.execFIFO = sess.execFIFO[1:]
				hasQueued = true
			}
			effectiveKind := tagKind
			if hasQueued && effectiveKind == StmtRollback && queued.kind == StmtOther {
				// PG replies CommandComplete("ROLLBACK") for ROLLBACK TO [SAVEPOINT].
				effectiveKind = StmtOther
			} else if effectiveKind == StmtOther && hasQueued {
				effectiveKind = queued.kind
			}
			txStatus := sess.txStatus
			// Track optimistic intra-batch/pipeline tx state; ReadyForQuery ('Z') remains authoritative.
			switch effectiveKind {
			case StmtBegin:
				sess.txStatus = 'T'
			case StmtCommit, StmtRollback:
				if !queued.chain {
					sess.txStatus = 'I'
				}
			}
			sess.mu.Unlock()
			p.completeInterleaveTurn(sess.id, queued.turn)

			switch effectiveKind {
			case StmtCommit:
				// Only real in-transaction commits increment counters or fire after_commit_before_ack.
				if txStatus == 'T' {
					p.mu.Lock()
					p.stats.CommitsObserved++
					p.mu.Unlock()
					p.recordEvent("tx_commit_ack_received", sess.id, map[string]any{"conn_id": sess.id})
					if rule, ok := p.matchRule("after_commit_before_ack"); ok {
						if drop, reset := p.applyFault(sess, rule, "after_commit_before_ack"); drop {
							return reset
						}
					}
				}
			case StmtRollback:
				p.mu.Lock()
				p.stats.RollbacksSeen++
				p.mu.Unlock()
				p.recordEvent("tx_rollback", sess.id, map[string]any{"conn_id": sess.id})
			case StmtBegin:
				p.recordEvent("tx_begin", sess.id, map[string]any{"conn_id": sess.id})
			case StmtWrite:
				if txStatus == 'T' {
					if rule, ok := p.matchRule("after_write_before_commit"); ok {
						if drop, reset := p.applyFault(sess, rule, "after_write_before_commit"); drop {
							return reset
						}
					}
				}
			}
		case 'E':
			var doneTurns []*activeTurn
			sess.mu.Lock()
			epoch := sess.recvSyncEpoch
			if len(sess.execFIFO) > 0 && sess.execFIFO[0].syncEpoch == epoch {
				if sess.execFIFO[0].mode == "simple" {
					bid := sess.execFIFO[0].batchID
					kept := sess.execFIFO[:0]
					for _, cmd := range sess.execFIFO {
						if cmd.syncEpoch == epoch && cmd.batchID == bid {
							if cmd.turn != nil {
								doneTurns = append(doneTurns, cmd.turn)
							}
							continue
						}
						kept = append(kept, cmd)
					}
					sess.execFIFO = kept
				} else {
					// Extended query error skips remaining messages until Sync / ReadyForQuery.
					sess.inErrorEpoch[epoch] = true
					sess.dropEpochOpsLocked(epoch, false)
					kept := sess.execFIFO[:0]
					for _, cmd := range sess.execFIFO {
						if cmd.syncEpoch == epoch {
							if cmd.turn != nil {
								doneTurns = append(doneTurns, cmd.turn)
							}
							continue
						}
						kept = append(kept, cmd)
					}
					sess.execFIFO = kept
				}
			} else {
				sess.inErrorEpoch[epoch] = true
				sess.dropEpochOpsLocked(epoch, false)
			}
			sess.mu.Unlock()
			for _, dt := range doneTurns {
				p.completeInterleaveTurn(sess.id, dt)
			}
		case 'Z':
			var doneTurns []*activeTurn
			sess.mu.Lock()
			if len(f.Body) == 1 {
				sess.txStatus = f.Body[0]
			}
			if !sess.startupDone {
				// Initial post-auth ReadyForQuery does not correspond to a client Query/Sync.
				sess.startupDone = true
				sess.mu.Unlock()
				break
			}
			doneEpoch := sess.recvSyncEpoch
			delete(sess.inErrorEpoch, doneEpoch)
			sess.dropEpochOpsLocked(doneEpoch, true)
			kept := sess.execFIFO[:0]
			for _, cmd := range sess.execFIFO {
				if cmd.syncEpoch <= doneEpoch {
					if cmd.turn != nil {
						doneTurns = append(doneTurns, cmd.turn)
					}
					continue
				}
				kept = append(kept, cmd)
			}
			sess.execFIFO = kept
			if sess.simpleTurn != nil {
				doneTurns = append(doneTurns, sess.simpleTurn)
				sess.simpleTurn = nil
			}
			sess.recvSyncEpoch++
			sess.mu.Unlock()
			for _, dt := range doneTurns {
				p.completeInterleaveTurn(sess.id, dt)
			}
		}

		if err := WriteAll(sess.clientConn, f.Raw); err != nil {
			return false
		}
	}
}

func (p *Proxy) hasArmedRule(eventName string) bool {
	if !p.armed.Load() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, rs := range p.rules {
		if !rs.matched && rs.rule.Event == eventName {
			return true
		}
	}
	return false
}

// checkClientBoundary evaluates before_begin and before_commit rules.
// before_commit is gated on an active transaction (txStatus == 'T', queued BEGIN, or prior
// intra-batch BEGIN). Multi-statement simple Query batches containing COMMIT after prior
// statements are rejected while before_commit is armed so faults never fire before BEGIN/INSERT run.
func (p *Proxy) checkClientBoundary(sess *session, infos []StmtInfo, isSimpleBatch bool) (drop bool, resetClient bool) {
	sess.mu.Lock()
	inTx := sess.effectiveInTxLocked()
	sess.mu.Unlock()

	hasPrior := false
	for i, info := range infos {
		switch info.Kind {
		case StmtBegin:
			inTx = true
			hasPrior = true
			if rule, ok := p.matchRule("before_begin"); ok {
				if d, r := p.applyFault(sess, rule, "before_begin"); d {
					return d, r
				}
			}
		case StmtCommit:
			if !inTx {
				hasPrior = true
				continue
			}
			if isSimpleBatch && i > 0 && hasPrior && p.hasArmedRule("before_commit") {
				p.recordEvent("unsupported_protocol_mode", sess.id, map[string]any{
					"conn_id": sess.id,
					"mode":    "multi_stmt_query_before_commit",
				})
				return true, true
			}
			if rule, ok := p.matchRule("before_commit"); ok {
				if d, r := p.applyFault(sess, rule, "before_commit"); d {
					return d, r
				}
			}
			if !info.Chain {
				inTx = false
			}
			hasPrior = true
		case StmtRollback:
			if !info.Chain {
				inTx = false
			}
			hasPrior = true
		default:
			hasPrior = true
		}
	}
	return false, false
}

func (p *Proxy) matchRule(eventName string) (FaultRule, bool) {
	if !p.armed.Load() {
		return FaultRule{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	var fired FaultRule
	didFire := false
	for _, rs := range p.rules {
		if rs.matched || rs.rule.Event != eventName {
			continue
		}
		rs.hits++
		if didFire || rs.hits != rs.rule.Occurrence {
			continue
		}
		if rs.rule.Probability > 0 && rs.rule.Probability < 1 && rs.rng.Float64() >= rs.rule.Probability {
			continue
		}
		rs.matched = true
		p.stats.TriggeredFaults++
		fired = rs.rule
		didFire = true
	}
	return fired, didFire
}

func (p *Proxy) applyFault(sess *session, rule FaultRule, eventName string) (drop bool, resetClient bool) {
	ev := p.recordEvent("fault_triggered", sess.id, map[string]any{
		"conn_id":    sess.id,
		"rule_id":    rule.ID,
		"boundary":   eventName,
		"action":     rule.Action,
		"occurrence": rule.Occurrence,
	})
	switch rule.Action {
	case "notify_only":
		return false, false
	case "close_connection", "drop_response":
		return true, true
	case "delay_response":
		d, err := time.ParseDuration(rule.Delay)
		if err == nil && d > 0 {
			timer := time.NewTimer(d)
			select {
			case <-timer.C:
			case <-sess.ctx.Done():
				timer.Stop()
				return true, false
			}
		}
		return false, false
	case "hold_for_trigger":
		holdTimeout := DefaultHoldTimeout
		if rule.HoldTimeout != "" {
			if d, err := time.ParseDuration(rule.HoldTimeout); err == nil && d > 0 {
				holdTimeout = d
			}
		}
		trigID := newTriggerID()
		h := &pendingHold{
			event: TriggerEvent{
				TriggerID: trigID,
				Rule:      rule,
				Event:     ev,
			},
			releaseCh: make(chan bool, 1),
		}
		p.trigMu.Lock()
		p.pending = append(p.pending, h)
		p.signalTriggerLocked()
		p.trigMu.Unlock()

		timer := time.NewTimer(holdTimeout)
		defer timer.Stop()
		select {
		case dropReq := <-h.releaseCh:
			if dropReq {
				return true, true
			}
			return false, false
		case <-timer.C:
			p.removePending(trigID)
			return true, true
		case <-sess.ctx.Done():
			p.removePending(trigID)
			return true, false
		}
	default:
		return false, false
	}
}

func (p *Proxy) removePending(triggerID string) {
	p.trigMu.Lock()
	defer p.trigMu.Unlock()
	for i, h := range p.pending {
		if h.event.TriggerID == triggerID {
			p.pending = append(p.pending[:i], p.pending[i+1:]...)
			if len(p.pending) > 0 {
				p.signalTriggerLocked()
			}
			return
		}
	}
}

func (p *Proxy) signalTriggerLocked() {
	select {
	case p.triggerSig <- struct{}{}:
	default:
	}
}

func (p *Proxy) recordEvent(evType, corrID string, payload any) domain.Event {
	var raw json.RawMessage
	if payload != nil {
		if b, err := json.Marshal(telemetry.RedactAny(payload)); err == nil {
			raw = b
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	ev := domain.Event{
		RunID:         p.runID,
		Sequence:      p.seq,
		Component:     p.component,
		Type:          evType,
		CorrelationID: telemetry.RedactDSN(corrID),
		OffsetNS:      time.Since(p.startTime).Nanoseconds(),
		OccurredAt:    time.Now().UTC(),
		Payload:       raw,
	}
	if len(p.events) >= p.maxEvents {
		p.stats.DroppedEvents++
		return ev
	}
	p.events = append(p.events, ev)
	return ev
}

// Events returns a copy of recorded redacted proxy events.
func (p *Proxy) Events() []domain.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]domain.Event, len(p.events))
	copy(out, p.events)
	return out
}

// Stats returns a snapshot of proxy counters.
func (p *Proxy) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats
}

func (p *Proxy) interleaveGate(sess *session, infos []StmtInfo, sqlText string) (turn *activeTurn, drop bool, resetClient bool) {
	ctrl := p.interleave.Load()
	if ctrl == nil {
		return nil, false, false
	}
	matched, kind, peekStep, planID, active := ctrl.matchAndPeek(infos, sqlText)
	if !active || !matched {
		return nil, false, false
	}
	slot, ok := ctrl.RegisterSession(sess.numID)
	if !ok {
		return nil, false, false
	}
	kindLabel := strings.ToLower(string(kind))
	hitMeta := map[string]any{
		"conn_id": sess.id,
		"slot":    slot,
		"step":    peekStep,
		"kind":    kindLabel,
	}
	if planID != "" {
		hitMeta["plan_id"] = planID
	}
	p.recordEvent("interleave_barrier_hit", sess.id, hitMeta)

	out := ctrl.acquireTurn(sess.ctx, slot, kind)
	if out.timedOut {
		meta := map[string]any{
			"conn_id":         sess.id,
			"slot":            slot,
			"step":            out.step,
			"kind":            kindLabel,
			"fail_on_timeout": out.failOnTimeout,
		}
		if out.planID != "" {
			meta["plan_id"] = out.planID
		}
		p.recordEvent("interleave_timeout", sess.id, meta)
		if !out.released {
			return nil, true, true
		}
		return nil, false, false
	}
	if !out.released {
		return nil, true, false
	}
	relMeta := map[string]any{
		"conn_id": sess.id,
		"slot":    slot,
		"step":    out.step,
		"kind":    kindLabel,
	}
	if out.planID != "" {
		relMeta["plan_id"] = out.planID
	}
	if out.peerDisconnected {
		relMeta["reason"] = "peer_disconnected"
	} else if out.planReset {
		relMeta["reason"] = "plan_reset"
	}
	p.recordEvent("interleave_released", sess.id, relMeta)
	if out.holdTurn {
		return &activeTurn{
			ctrl:       ctrl,
			slot:       slot,
			step:       out.step,
			generation: out.generation,
			kind:       kind,
		}, false, false
	}
	return nil, false, false
}

func (p *Proxy) completeInterleaveTurn(connID string, turn *activeTurn) {
	if turn == nil {
		return
	}
	completedNow, planID, stepsExecuted := turn.ctrl.completeTurn(turn.slot, turn.step, turn.generation)
	if completedNow {
		meta := map[string]any{
			"conn_id":        connID,
			"slot":           turn.slot,
			"step":           turn.step,
			"kind":           strings.ToLower(string(turn.kind)),
			"steps_executed": stepsExecuted,
		}
		if planID != "" {
			meta["plan_id"] = planID
		}
		p.recordEvent("interleave_schedule_completed", connID, meta)
	}
}

func (p *Proxy) ensureInterleave() *InterleaveController {
	p.interleaveMu.Lock()
	defer p.interleaveMu.Unlock()
	if ctrl := p.interleave.Load(); ctrl != nil {
		return ctrl
	}
	ctrl, _ := NewInterleaveController(nil)
	p.interleave.Store(ctrl)
	return ctrl
}

// ControlHandler serves authenticated control-plane endpoints intended strictly for the mgmt interface.
func (p *Proxy) ControlHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", p.auth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "armed": p.armed.Load()})
	}))
	mux.HandleFunc("POST /arm", p.auth(func(w http.ResponseWriter, _ *http.Request) {
		p.Arm()
		p.recordEvent("proxy_armed", "", map[string]any{"armed": true})
		writeJSON(w, http.StatusOK, map[string]any{"armed": true})
	}))
	mux.HandleFunc("POST /disarm", p.auth(func(w http.ResponseWriter, _ *http.Request) {
		p.Disarm()
		writeJSON(w, http.StatusOK, map[string]any{"armed": false})
	}))
	mux.HandleFunc("GET /events", p.auth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, p.Events())
	}))
	mux.HandleFunc("GET /stats", p.auth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, p.Stats())
	}))
	mux.HandleFunc("GET /trigger/wait", p.auth(p.handleTriggerWait))
	mux.HandleFunc("POST /trigger/release", p.auth(p.handleTriggerRelease))
	mux.HandleFunc("POST /interleave/plan", p.auth(p.handleInterleavePlan))
	mux.HandleFunc("POST /interleave/reset", p.auth(p.handleInterleaveReset))
	mux.HandleFunc("GET /interleave/status", p.auth(p.handleInterleaveStatus))
	return mux
}

func (p *Proxy) handleInterleavePlan(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil {
		http.Error(w, "request body is required", http.StatusBadRequest)
		return
	}
	var plan InterleavePlan
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&plan); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		http.Error(w, "trailing json", http.StatusBadRequest)
		return
	}
	if err := plan.Validate(); err != nil {
		http.Error(w, telemetry.SafeError(err), http.StatusBadRequest)
		return
	}
	ctrl := p.ensureInterleave()
	if err := ctrl.Reset(&plan); err != nil {
		http.Error(w, telemetry.SafeError(err), http.StatusBadRequest)
		return
	}
	meta := map[string]any{
		"sessions":        plan.Sessions,
		"schedule_len":    len(plan.Schedule),
		"fail_on_timeout": plan.FailOnTimeout,
	}
	if plan.ID != "" {
		meta["plan_id"] = telemetry.RedactDSN(plan.ID)
	}
	p.recordEvent("interleave_plan_armed", "", meta)
	writeJSON(w, http.StatusOK, ctrl.Status())
}

func (p *Proxy) handleInterleaveReset(w http.ResponseWriter, r *http.Request) {
	hasPlanField := false
	var plan *InterleavePlan
	if r.Body != nil {
		var body struct {
			Plan json.RawMessage `json:"plan"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			if !errors.Is(err, io.EOF) {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
		} else {
			var extra any
			if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
				http.Error(w, "trailing json", http.StatusBadRequest)
				return
			}
			if len(body.Plan) > 0 {
				hasPlanField = true
				trimmed := strings.TrimSpace(string(body.Plan))
				if trimmed != "null" {
					var parsed InterleavePlan
					pdec := json.NewDecoder(strings.NewReader(trimmed))
					pdec.DisallowUnknownFields()
					if err := pdec.Decode(&parsed); err != nil {
						http.Error(w, "invalid plan json", http.StatusBadRequest)
						return
					}
					var pextra any
					if err := pdec.Decode(&pextra); !errors.Is(err, io.EOF) {
						http.Error(w, "trailing plan json", http.StatusBadRequest)
						return
					}
					plan = &parsed
				}
			}
		}
	}

	ctrl := p.interleave.Load()
	if hasPlanField {
		if plan != nil {
			if err := plan.Validate(); err != nil {
				http.Error(w, telemetry.SafeError(err), http.StatusBadRequest)
				return
			}
		}
		ctrl = p.ensureInterleave()
		if err := ctrl.Reset(plan); err != nil {
			http.Error(w, telemetry.SafeError(err), http.StatusBadRequest)
			return
		}
		if plan != nil {
			meta := map[string]any{
				"sessions":        plan.Sessions,
				"schedule_len":    len(plan.Schedule),
				"fail_on_timeout": plan.FailOnTimeout,
			}
			if plan.ID != "" {
				meta["plan_id"] = telemetry.RedactDSN(plan.ID)
			}
			p.recordEvent("interleave_plan_armed", "", meta)
		}
		writeJSON(w, http.StatusOK, ctrl.Status())
		return
	}
	if ctrl == nil {
		writeJSON(w, http.StatusOK, InterleaveStatus{Executed: []int{}})
		return
	}
	ctrl.ResetCurrent()
	writeJSON(w, http.StatusOK, ctrl.Status())
}

func (p *Proxy) handleInterleaveStatus(w http.ResponseWriter, _ *http.Request) {
	ctrl := p.interleave.Load()
	if ctrl == nil {
		writeJSON(w, http.StatusOK, InterleaveStatus{Executed: []int{}})
		return
	}
	writeJSON(w, http.StatusOK, ctrl.Status())
}

func (p *Proxy) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if p.controlToken != "" {
			want := "Bearer " + p.controlToken
			got := r.Header.Get("Authorization")
			if len(got) != len(want) || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next(w, r)
	}
}

func (p *Proxy) handleTriggerWait(w http.ResponseWriter, r *http.Request) {
	waitDur := 2 * time.Second
	if raw := r.URL.Query().Get("timeout"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 || d > 30*time.Second {
			http.Error(w, "invalid timeout", http.StatusBadRequest)
			return
		}
		waitDur = d
	}
	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	for {
		p.trigMu.Lock()
		if len(p.pending) > 0 {
			ev := p.pending[0].event
			if len(p.pending) > 1 {
				p.signalTriggerLocked()
			}
			p.trigMu.Unlock()
			writeJSON(w, http.StatusOK, ev)
			return
		}
		p.trigMu.Unlock()

		select {
		case <-p.triggerSig:
		case <-timer.C:
			w.WriteHeader(http.StatusNoContent)
			return
		case <-r.Context().Done():
			return
		case <-p.ctx.Done():
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
}

func (p *Proxy) handleTriggerRelease(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil {
		http.Error(w, "request body is required", http.StatusBadRequest)
		return
	}
	var body struct {
		TriggerID string `json:"trigger_id"`
		Drop      *bool  `json:"drop"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		http.Error(w, "trailing json", http.StatusBadRequest)
		return
	}
	if body.Drop == nil {
		http.Error(w, "drop field is required", http.StatusBadRequest)
		return
	}
	p.trigMu.Lock()
	var target *pendingHold
	if body.TriggerID == "" && len(p.pending) > 0 {
		target = p.pending[0]
		p.pending = p.pending[1:]
	} else {
		for i, h := range p.pending {
			if h.event.TriggerID == body.TriggerID {
				target = h
				p.pending = append(p.pending[:i], p.pending[i+1:]...)
				break
			}
		}
	}
	if len(p.pending) > 0 {
		p.signalTriggerLocked()
	}
	p.trigMu.Unlock()
	if target == nil {
		http.Error(w, "no matching pending trigger", http.StatusConflict)
		return
	}
	select {
	case target.releaseCh <- *body.Drop:
	default:
	}
	writeJSON(w, http.StatusOK, map[string]any{"released": target.event.TriggerID, "drop": *body.Drop})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func newTriggerID() string {
	var b [8]byte
	if _, err := crand.Read(b[:]); err != nil {
		return "trig-" + strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return "trig-" + hex.EncodeToString(b[:])
}

func setLingerZero(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
}
