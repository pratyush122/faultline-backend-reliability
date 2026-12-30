package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const (
	// MinInterleaveSessions is the minimum session count allowed in an InterleavePlan.
	MinInterleaveSessions = 2
	// MaxInterleaveSessions is the maximum session count allowed in an InterleavePlan.
	MaxInterleaveSessions = 4
	// MaxInterleaveSchedule is the maximum number of steps allowed in an InterleavePlan schedule.
	MaxInterleaveSchedule = 64
	// MaxInterleaveIDLen bounds the optional plan identifier length.
	MaxInterleaveIDLen = 128
	// MaxInterleaveSQLFilterLen bounds the optional case-insensitive SQL substring filter.
	MaxInterleaveSQLFilterLen = 256
	// DefaultBarrierTimeout is used when InterleavePlan.BarrierTimeout is omitted.
	DefaultBarrierTimeout = 5 * time.Second
	// MaxBarrierTimeout caps InterleavePlan.BarrierTimeout so sessions can never wait unboundedly.
	MaxBarrierTimeout = 30 * time.Second
	// maxGeneratedTotalSteps guards GenerateSchedules against absurd total-length allocations.
	maxGeneratedTotalSteps = 1024
)

var validInterleaveKinds = map[string]StmtKind{
	"read":     StmtRead,
	"write":    StmtWrite,
	"begin":    StmtBegin,
	"commit":   StmtCommit,
	"rollback": StmtRollback,
}

var allTrackedStmtKinds = map[StmtKind]bool{
	StmtRead:     true,
	StmtWrite:    true,
	StmtBegin:    true,
	StmtCommit:   true,
	StmtRollback: true,
}

// InterleavePlan configures deterministic multi-session SQL statement interleaving across 2..4 sessions.
type InterleavePlan struct {
	ID               string   `json:"id,omitempty"`
	Sessions         int      `json:"sessions"`
	MatchKinds       []string `json:"match_kinds,omitempty"`
	MatchSQLContains string   `json:"match_sql_contains,omitempty"`
	Schedule         []int    `json:"schedule"`
	BarrierTimeout   string   `json:"barrier_timeout,omitempty"`
	FailOnTimeout    bool     `json:"fail_on_timeout,omitempty"`
}

// Validate enforces strict bounds on session count, schedule entries, match kinds, and barrier timeout.
func (p *InterleavePlan) Validate() error {
	if p == nil {
		return errors.New("interleave plan is nil")
	}
	if len(p.ID) > MaxInterleaveIDLen {
		return fmt.Errorf("id length must be <= %d", MaxInterleaveIDLen)
	}
	if p.Sessions < MinInterleaveSessions || p.Sessions > MaxInterleaveSessions {
		return fmt.Errorf("sessions must be in [%d, %d], got %d", MinInterleaveSessions, MaxInterleaveSessions, p.Sessions)
	}
	if len(p.Schedule) == 0 || len(p.Schedule) > MaxInterleaveSchedule {
		return fmt.Errorf("schedule length must be in [1, %d], got %d", MaxInterleaveSchedule, len(p.Schedule))
	}
	for i, slot := range p.Schedule {
		if slot < 0 || slot >= p.Sessions {
			return fmt.Errorf("schedule[%d] slot %d out of range [0, %d)", i, slot, p.Sessions)
		}
	}
	for _, k := range p.MatchKinds {
		if _, ok := validInterleaveKinds[k]; !ok {
			return fmt.Errorf("unsupported match_kind %q", k)
		}
	}
	if len(p.MatchSQLContains) > MaxInterleaveSQLFilterLen {
		return fmt.Errorf("match_sql_contains length must be <= %d", MaxInterleaveSQLFilterLen)
	}
	if p.BarrierTimeout != "" {
		d, err := time.ParseDuration(p.BarrierTimeout)
		if err != nil || d <= 0 || d > MaxBarrierTimeout {
			return fmt.Errorf("barrier_timeout must be in (0, %s], got %q", MaxBarrierTimeout, p.BarrierTimeout)
		}
	}
	return nil
}

func (p *InterleavePlan) parsedBarrierTimeout() time.Duration {
	if p == nil || p.BarrierTimeout == "" {
		return DefaultBarrierTimeout
	}
	d, err := time.ParseDuration(p.BarrierTimeout)
	if err != nil || d <= 0 || d > MaxBarrierTimeout {
		return DefaultBarrierTimeout
	}
	return d
}

func (p *InterleavePlan) clone() *InterleavePlan {
	if p == nil {
		return nil
	}
	cp := *p
	if p.MatchKinds != nil {
		cp.MatchKinds = make([]string, len(p.MatchKinds))
		copy(cp.MatchKinds, p.MatchKinds)
	}
	if p.Schedule != nil {
		cp.Schedule = make([]int, len(p.Schedule))
		copy(cp.Schedule, p.Schedule)
	}
	return &cp
}

func (p *InterleavePlan) redactedClone() *InterleavePlan {
	cp := p.clone()
	if cp == nil {
		return nil
	}
	if cp.ID != "" {
		cp.ID = telemetry.RedactDSN(cp.ID)
	}
	// Never expose raw SQL filter literals via status endpoints or logs.
	if cp.MatchSQLContains != "" {
		cp.MatchSQLContains = telemetry.RedactedValue
	}
	return cp
}

// GenerateSchedules deterministically enumerates interleaving schedules in lexicographical order
// where each session in [0, sessions) appears exactly stepsPerSession times, capped at maxSchedules.
func GenerateSchedules(sessions, stepsPerSession, maxSchedules int) [][]int {
	if sessions < 1 || stepsPerSession < 1 || maxSchedules <= 0 {
		return nil
	}
	if sessions > MaxInterleaveSchedule || stepsPerSession > maxGeneratedTotalSteps {
		return nil
	}
	total := sessions * stepsPerSession
	if total <= 0 || total > maxGeneratedTotalSteps {
		return nil
	}

	remaining := make([]int, sessions)
	for i := range remaining {
		remaining[i] = stepsPerSession
	}
	cur := make([]int, total)
	var out [][]int

	var dfs func(depth int)
	dfs = func(depth int) {
		if len(out) >= maxSchedules {
			return
		}
		if depth == total {
			cp := make([]int, total)
			copy(cp, cur)
			out = append(out, cp)
			return
		}
		for s := 0; s < sessions; s++ {
			if remaining[s] == 0 {
				continue
			}
			cur[depth] = s
			remaining[s]--
			dfs(depth + 1)
			remaining[s]++
			if len(out) >= maxSchedules {
				return
			}
		}
	}
	dfs(0)
	return out
}

// InterleaveStatus reports the live redacted state of an InterleaveController.
type InterleaveStatus struct {
	Armed              bool            `json:"armed"`
	Plan               *InterleavePlan `json:"plan,omitempty"`
	NextStep           int             `json:"next_step"`
	Executed           []int           `json:"executed"`
	TimedOut           bool            `json:"timed_out"`
	Completed          bool            `json:"completed"`
	RegisteredSessions int             `json:"registered_sessions"`
}

// InterleaveController coordinates deterministic SQL turn-taking across concurrent proxy sessions.
// It uses a close-and-replace broadcast channel so waiting sessions wake immediately on turn handoff,
// sibling disconnect, reset, timeout, or context cancellation with zero leaked helper goroutines.
type InterleaveController struct {
	mu           sync.Mutex
	notify       chan struct{}
	generation   uint64
	plan         *InterleavePlan
	armed        bool
	matchKinds   map[StmtKind]bool
	matchSQLFold string
	timeout      time.Duration
	nextStep     int
	executed     []int
	turnInFlight bool
	inFlightSlot int
	inFlightStep int
	timedOut     bool
	completed    bool
	slotToConn   map[int]uint64
	connToSlot   map[uint64]int
	seenSlots    map[int]bool
}

// NewInterleaveController constructs a thread-safe interleaving coordinator.
// Passing a nil plan returns a valid disarmed controller.
func NewInterleaveController(plan *InterleavePlan) (*InterleaveController, error) {
	c := &InterleaveController{
		notify:     make(chan struct{}),
		slotToConn: make(map[int]uint64),
		connToSlot: make(map[uint64]int),
		seenSlots:  make(map[int]bool),
	}
	if plan != nil {
		if err := c.Reset(plan); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (c *InterleaveController) broadcastLocked() {
	close(c.notify)
	c.notify = make(chan struct{})
}

func (c *InterleaveController) broadcast() {
	c.mu.Lock()
	c.broadcastLocked()
	c.mu.Unlock()
}

// IsArmed reports whether an active interleave plan is loaded.
func (c *InterleaveController) IsArmed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.armed && c.plan != nil
}

// Reset validates and installs plan (or disarms if nil), resets progress, and wakes any waiters.
func (c *InterleaveController) Reset(plan *InterleavePlan) error {
	var cloned *InterleavePlan
	var kinds map[StmtKind]bool
	var sqlFold string
	timeout := DefaultBarrierTimeout
	if plan != nil {
		if err := plan.Validate(); err != nil {
			return err
		}
		cloned = plan.clone()
		if len(cloned.MatchKinds) == 0 {
			kinds = allTrackedStmtKinds
		} else {
			kinds = make(map[StmtKind]bool, len(cloned.MatchKinds))
			for _, k := range cloned.MatchKinds {
				kinds[validInterleaveKinds[k]] = true
			}
		}
		sqlFold = strings.ToLower(cloned.MatchSQLContains)
		timeout = cloned.parsedBarrierTimeout()
	}

	c.mu.Lock()
	c.generation++
	c.plan = cloned
	c.armed = cloned != nil
	c.matchKinds = kinds
	c.matchSQLFold = sqlFold
	c.timeout = timeout
	c.nextStep = 0
	c.executed = nil
	c.turnInFlight = false
	c.inFlightSlot = -1
	c.inFlightStep = -1
	c.timedOut = false
	c.completed = false
	c.slotToConn = make(map[int]uint64)
	c.connToSlot = make(map[uint64]int)
	c.seenSlots = make(map[int]bool)
	c.broadcastLocked()
	c.mu.Unlock()
	return nil
}

// ResetCurrent resets execution progress while keeping the currently loaded plan intact.
func (c *InterleaveController) ResetCurrent() {
	c.mu.Lock()
	c.generation++
	c.nextStep = 0
	c.executed = nil
	c.turnInFlight = false
	c.inFlightSlot = -1
	c.inFlightStep = -1
	c.timedOut = false
	c.completed = false
	c.slotToConn = make(map[int]uint64)
	c.connToSlot = make(map[uint64]int)
	c.seenSlots = make(map[int]bool)
	c.broadcastLocked()
	c.mu.Unlock()
}

// RegisterSession assigns the lowest free slot index [0, plan.Sessions) to connID.
// Calling RegisterSession again with the same connID returns its existing slot.
func (c *InterleaveController) RegisterSession(connID uint64) (slot int, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.armed || c.plan == nil {
		return -1, false
	}
	if existing, exists := c.connToSlot[connID]; exists {
		return existing, true
	}
	for s := 0; s < c.plan.Sessions; s++ {
		if _, occupied := c.slotToConn[s]; !occupied {
			c.slotToConn[s] = connID
			c.connToSlot[connID] = s
			c.seenSlots[s] = true
			c.broadcastLocked()
			return s, true
		}
	}
	return -1, false
}

// UnregisterSession removes connID's slot registration, releases any in-flight turn it held,
// and wakes all waiting sibling sessions so closing one client never hangs another.
func (c *InterleaveController) UnregisterSession(connID uint64) {
	c.mu.Lock()
	slot, exists := c.connToSlot[connID]
	if !exists {
		c.mu.Unlock()
		return
	}
	delete(c.connToSlot, connID)
	delete(c.slotToConn, slot)
	if c.turnInFlight && c.inFlightSlot == slot {
		c.turnInFlight = false
		c.inFlightSlot = -1
		c.inFlightStep = -1
	}
	c.broadcastLocked()
	c.mu.Unlock()
}

// Matches reports whether kind and sqlText match the loaded plan's filter.
// Raw sqlText is only inspected in memory and never stored or logged.
func (c *InterleaveController) Matches(kind StmtKind, sqlText string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.matchesLocked(kind, sqlText)
}

func (c *InterleaveController) matchesLocked(kind StmtKind, sqlText string) bool {
	if c.plan == nil {
		return false
	}
	if !c.matchKinds[kind] {
		return false
	}
	if c.matchSQLFold != "" && !strings.Contains(strings.ToLower(sqlText), c.matchSQLFold) {
		return false
	}
	return true
}

func (c *InterleaveController) matchAndPeekLocked(infos []StmtInfo, sqlText string) (matched bool, kind StmtKind, step int, planID string, active bool) {
	if !c.armed || c.plan == nil || c.completed {
		return false, StmtOther, -1, "", false
	}
	for _, info := range infos {
		if c.matchesLocked(info.Kind, sqlText) {
			return true, info.Kind, c.nextStep, telemetry.RedactDSN(c.plan.ID), true
		}
	}
	return false, StmtOther, -1, "", true
}

func (c *InterleaveController) matchAndPeek(infos []StmtInfo, sqlText string) (matched bool, kind StmtKind, step int, planID string, active bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.matchAndPeekLocked(infos, sqlText)
}

type waitOutcome struct {
	released         bool
	timedOut         bool
	step             int
	generation       uint64
	holdTurn         bool
	completedNow     bool
	peerDisconnected bool
	planReset        bool
	failOnTimeout    bool
	planID           string
}

// WaitTurn blocks until slot reaches its scheduled turn in the plan, the schedule completes or times out,
// the expected sibling disconnects, the plan is reset, or ctx is canceled.
// WaitTurn advances nextStep immediately upon acquiring the turn for standalone controller callers.
func (c *InterleaveController) WaitTurn(ctx context.Context, slot int, kind StmtKind) (released bool, timedOut bool, step int) {
	out := c.waitForTurn(ctx, slot, kind, false)
	return out.released, out.timedOut, out.step
}

// acquireTurn is used by Proxy so a turn remains held until upstream PostgreSQL acknowledges the statement
// (via completeTurn), guaranteeing strict wire-level execution ordering across sockets.
func (c *InterleaveController) acquireTurn(ctx context.Context, slot int, kind StmtKind) waitOutcome {
	return c.waitForTurn(ctx, slot, kind, true)
}

func (c *InterleaveController) waitForTurn(ctx context.Context, slot int, _ StmtKind, holdUntilComplete bool) waitOutcome {
	c.mu.Lock()
	if !c.armed || c.plan == nil || c.completed || slot < 0 || slot >= c.plan.Sessions {
		step := -1
		planID := ""
		if c.plan != nil {
			planID = telemetry.RedactDSN(c.plan.ID)
		}
		c.mu.Unlock()
		return waitOutcome{released: true, step: step, planID: planID}
	}
	startGen := c.generation
	timeout := c.timeout
	failOnTimeout := c.plan.FailOnTimeout
	planID := telemetry.RedactDSN(c.plan.ID)
	c.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		c.mu.Lock()
		if c.generation != startGen || !c.armed || c.plan == nil || c.completed {
			step := c.nextStep
			planReset := c.generation != startGen
			c.mu.Unlock()
			return waitOutcome{released: true, step: step, generation: startGen, planReset: planReset, planID: planID}
		}
		if c.timedOut {
			step := c.nextStep
			c.mu.Unlock()
			return waitOutcome{
				released:      !failOnTimeout,
				timedOut:      true,
				step:          step,
				generation:    startGen,
				failOnTimeout: failOnTimeout,
				planID:        planID,
			}
		}
		if c.nextStep >= len(c.plan.Schedule) {
			c.completed = true
			c.broadcastLocked()
			step := c.nextStep
			c.mu.Unlock()
			return waitOutcome{released: true, step: step, generation: startGen, planID: planID}
		}
		expected := c.plan.Schedule[c.nextStep]
		if !c.turnInFlight && expected == slot {
			step := c.nextStep
			c.executed = append(c.executed, slot)
			if holdUntilComplete {
				c.turnInFlight = true
				c.inFlightSlot = slot
				c.inFlightStep = step
				c.mu.Unlock()
				return waitOutcome{
					released:   true,
					step:       step,
					generation: startGen,
					holdTurn:   true,
					planID:     planID,
				}
			}
			c.nextStep++
			completedNow := false
			if c.nextStep >= len(c.plan.Schedule) {
				c.completed = true
				completedNow = true
			}
			c.broadcastLocked()
			c.mu.Unlock()
			return waitOutcome{
				released:     true,
				step:         step,
				generation:   startGen,
				completedNow: completedNow,
				planID:       planID,
			}
		}
		// If the slot we are waiting on already connected earlier and has disconnected,
		// release immediately rather than blocking until BarrierTimeout.
		checkSlot := expected
		if c.turnInFlight {
			checkSlot = c.inFlightSlot
		}
		if checkSlot != slot && c.seenSlots[checkSlot] {
			if _, stillConnected := c.slotToConn[checkSlot]; !stillConnected {
				if c.turnInFlight && c.inFlightSlot == checkSlot {
					c.turnInFlight = false
					c.inFlightSlot = -1
					c.inFlightStep = -1
				}
				step := c.nextStep
				c.mu.Unlock()
				return waitOutcome{
					released:         true,
					step:             step,
					generation:       startGen,
					peerDisconnected: true,
					planID:           planID,
				}
			}
		}
		ch := c.notify
		c.mu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return waitOutcome{released: false, step: -1, generation: startGen, planID: planID}
		case <-timer.C:
			c.mu.Lock()
			if c.generation != startGen || !c.armed || c.plan == nil || c.completed {
				step := c.nextStep
				planReset := c.generation != startGen
				c.mu.Unlock()
				return waitOutcome{released: true, step: step, generation: startGen, planReset: planReset, planID: planID}
			}
			// Re-check turn ownership in case we woke simultaneously with timer expiry.
			if !c.turnInFlight && c.nextStep < len(c.plan.Schedule) && c.plan.Schedule[c.nextStep] == slot {
				c.mu.Unlock()
				continue
			}
			c.timedOut = true
			step := c.nextStep
			c.broadcastLocked()
			c.mu.Unlock()
			return waitOutcome{
				released:      !failOnTimeout,
				timedOut:      true,
				step:          step,
				generation:    startGen,
				failOnTimeout: failOnTimeout,
				planID:        planID,
			}
		}
	}
}

func (c *InterleaveController) completeTurn(slot, step int, generation uint64) (completedNow bool, planID string, stepsExecuted int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation || !c.turnInFlight || c.inFlightSlot != slot || c.inFlightStep != step {
		return false, "", 0
	}
	c.turnInFlight = false
	c.inFlightSlot = -1
	c.inFlightStep = -1
	if c.plan != nil {
		planID = telemetry.RedactDSN(c.plan.ID)
		c.nextStep++
		if c.nextStep >= len(c.plan.Schedule) {
			c.completed = true
			completedNow = true
		}
		stepsExecuted = len(c.executed)
	}
	c.broadcastLocked()
	return completedNow, planID, stepsExecuted
}

func (c *InterleaveController) abortTurn(slot, step int, generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation || !c.turnInFlight || c.inFlightSlot != slot || c.inFlightStep != step {
		return
	}
	c.turnInFlight = false
	c.inFlightSlot = -1
	c.inFlightStep = -1
	c.broadcastLocked()
}

// Status returns a deep-copied, redacted snapshot of the controller state.
func (c *InterleaveController) Status() InterleaveStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	executed := make([]int, len(c.executed))
	copy(executed, c.executed)
	return InterleaveStatus{
		Armed:              c.armed,
		Plan:               c.plan.redactedClone(),
		NextStep:           c.nextStep,
		Executed:           executed,
		TimedOut:           c.timedOut,
		Completed:          c.completed,
		RegisteredSessions: len(c.connToSlot),
	}
}
