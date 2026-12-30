package postgres

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

func TestInterleavePlanValidate(t *testing.T) {
	maxSched := make([]int, MaxInterleaveSchedule)
	for i := range maxSched {
		maxSched[i] = i % 4
	}
	validCases := []struct {
		name string
		plan InterleavePlan
	}{
		{
			name: "minimal",
			plan: InterleavePlan{Sessions: 2, Schedule: []int{0, 1}},
		},
		{
			name: "full max bounds",
			plan: InterleavePlan{
				ID:               "plan-max",
				Sessions:         4,
				MatchKinds:       []string{"read", "write", "begin", "commit", "rollback"},
				MatchSQLContains: "accounts",
				Schedule:         maxSched,
				BarrierTimeout:   "30s",
				FailOnTimeout:    true,
			},
		},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if err := tc.plan.Validate(); err != nil {
				t.Fatalf("expected valid plan, got %v", err)
			}
		})
	}

	var nilPlan *InterleavePlan
	if err := nilPlan.Validate(); err == nil {
		t.Fatal("expected error for nil plan")
	}

	tooLongSched := make([]int, MaxInterleaveSchedule+1)
	invalidCases := []struct {
		name       string
		plan       InterleavePlan
		forbidText string
	}{
		{
			name: "sessions too low",
			plan: InterleavePlan{Sessions: 1, Schedule: []int{0}},
		},
		{
			name: "sessions too high",
			plan: InterleavePlan{Sessions: 5, Schedule: []int{0, 1}},
		},
		{
			name: "empty schedule",
			plan: InterleavePlan{Sessions: 2, Schedule: nil},
		},
		{
			name: "schedule too long",
			plan: InterleavePlan{Sessions: 2, Schedule: tooLongSched},
		},
		{
			name: "negative slot",
			plan: InterleavePlan{Sessions: 2, Schedule: []int{0, -1}},
		},
		{
			name: "slot out of range",
			plan: InterleavePlan{Sessions: 2, Schedule: []int{0, 2}},
		},
		{
			name: "unknown match_kind",
			plan: InterleavePlan{Sessions: 2, MatchKinds: []string{"drop"}, Schedule: []int{0, 1}},
		},
		{
			name: "uppercase match_kind",
			plan: InterleavePlan{Sessions: 2, MatchKinds: []string{"READ"}, Schedule: []int{0, 1}},
		},
		{
			name: "empty match_kind entry",
			plan: InterleavePlan{Sessions: 2, MatchKinds: []string{""}, Schedule: []int{0, 1}},
		},
		{
			name: "invalid barrier_timeout syntax",
			plan: InterleavePlan{Sessions: 2, Schedule: []int{0, 1}, BarrierTimeout: "soon"},
		},
		{
			name: "zero barrier_timeout",
			plan: InterleavePlan{Sessions: 2, Schedule: []int{0, 1}, BarrierTimeout: "0s"},
		},
		{
			name: "negative barrier_timeout",
			plan: InterleavePlan{Sessions: 2, Schedule: []int{0, 1}, BarrierTimeout: "-1s"},
		},
		{
			name: "barrier_timeout exceeds max",
			plan: InterleavePlan{Sessions: 2, Schedule: []int{0, 1}, BarrierTimeout: "31s"},
		},
		{
			name: "id too long",
			plan: InterleavePlan{ID: strings.Repeat("x", MaxInterleaveIDLen+1), Sessions: 2, Schedule: []int{0, 1}},
		},
		{
			name:       "sql filter too long without echoing raw literal",
			plan:       InterleavePlan{Sessions: 2, MatchSQLContains: "SUPER_SECRET_SQL_" + strings.Repeat("a", MaxInterleaveSQLFilterLen), Schedule: []int{0, 1}},
			forbidText: "SUPER_SECRET_SQL_",
		},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			err := tc.plan.Validate()
			if err == nil {
				t.Fatal("expected validation error, got nil")
			}
			if tc.forbidText != "" && strings.Contains(err.Error(), tc.forbidText) {
				t.Fatalf("error leaked raw SQL filter literal: %v", err)
			}
		})
	}
}

func TestGenerateSchedules(t *testing.T) {
	got := GenerateSchedules(2, 2, 100)
	want := [][]int{
		{0, 0, 1, 1},
		{0, 1, 0, 1},
		{0, 1, 1, 0},
		{1, 0, 0, 1},
		{1, 0, 1, 0},
		{1, 1, 0, 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("2x2 schedules mismatch:\n got: %v\nwant: %v", got, want)
	}

	// Verify slice independence.
	got[0][0] = 99
	if got[1][0] != 0 {
		t.Fatal("generated schedule slices alias backing memory")
	}

	// Verify deterministic cap on 2x2 and combinatorial safety on larger bounds.
	capped := GenerateSchedules(2, 2, 3)
	if !reflect.DeepEqual(capped, want[:3]) {
		t.Fatalf("capped 2x2 mismatch: got %v want %v", capped, want[:3])
	}
	large := GenerateSchedules(4, 4, 10)
	if len(large) != 10 {
		t.Fatalf("expected cap of 10 on 4x4, got %d", len(large))
	}
	for _, s := range large {
		if len(s) != 16 {
			t.Fatalf("expected schedule len 16, got %d", len(s))
		}
	}

	// Invalid / zero parameters return nil safely.
	if GenerateSchedules(0, 2, 10) != nil || GenerateSchedules(2, 0, 10) != nil || GenerateSchedules(2, 2, 0) != nil {
		t.Fatal("expected nil for non-positive inputs")
	}
}

func TestInterleaveControllerBarrierTimeoutAndNoLeaks(t *testing.T) {
	before := runtime.NumGoroutine()

	ctrl, err := NewInterleaveController(&InterleavePlan{
		ID:             "timeout-release",
		Sessions:       2,
		Schedule:       []int{0, 1},
		BarrierTimeout: "60ms",
		FailOnTimeout:  false,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, ok0 := ctrl.RegisterSession(1)
	s1, ok1 := ctrl.RegisterSession(2)
	if !ok0 || !ok1 {
		t.Fatal("expected both sessions registered")
	}
	// Overflow 3rd session must be rejected cleanly.
	if slot, ok := ctrl.RegisterSession(3); ok || slot != -1 {
		t.Fatalf("expected overflow session rejected, got slot=%d ok=%v", slot, ok)
	}

	released, timedOut, step := ctrl.WaitTurn(context.Background(), s1, StmtRead)
	if !released || !timedOut || step != 0 {
		t.Fatalf("expected safe timeout release (true, true, 0), got (%v, %v, %d)", released, timedOut, step)
	}
	if !ctrl.Status().TimedOut {
		t.Fatal("expected Status().TimedOut == true")
	}

	// Subsequent call on timed-out controller returns immediately without waiting another 60ms.
	start := time.Now()
	released, timedOut, _ = ctrl.WaitTurn(context.Background(), s1, StmtRead)
	if !released || !timedOut || time.Since(start) > 40*time.Millisecond {
		t.Fatalf("expected immediate timeout return, got released=%v timedOut=%v elapsed=%v", released, timedOut, time.Since(start))
	}

	// FailOnTimeout: true returns released=false, timedOut=true.
	if err := ctrl.Reset(&InterleavePlan{
		ID:             "timeout-fail",
		Sessions:       2,
		Schedule:       []int{0, 1},
		BarrierTimeout: "60ms",
		FailOnTimeout:  true,
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = ctrl.RegisterSession(10)
	s1, _ = ctrl.RegisterSession(20)
	released, timedOut, _ = ctrl.WaitTurn(context.Background(), s1, StmtRead)
	if released || !timedOut {
		t.Fatalf("expected FailOnTimeout to return (false, true), got (%v, %v)", released, timedOut)
	}

	time.Sleep(20 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after > before+1 {
		t.Fatalf("goroutine leak detected: before=%d after=%d", before, after)
	}
}

func TestInterleaveControllerDisconnectCancelAndResetWakeSibling(t *testing.T) {
	ctrl, err := NewInterleaveController(&InterleavePlan{
		ID:             "disconnect-test",
		Sessions:       2,
		Schedule:       []int{0, 1},
		BarrierTimeout: "10s",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ctrl.RegisterSession(100)
	s1, _ := ctrl.RegisterSession(200)

	type outcome struct {
		released bool
		timedOut bool
		step     int
	}
	ch := make(chan outcome, 1)
	go func() {
		rel, to, step := ctrl.WaitTurn(context.Background(), s1, StmtRead)
		ch <- outcome{rel, to, step}
	}()

	time.Sleep(25 * time.Millisecond)
	ctrl.UnregisterSession(100)

	select {
	case got := <-ch:
		if !got.released || got.timedOut {
			t.Fatalf("expected sibling released cleanly on disconnect, got %+v", got)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("sibling remained blocked after peer disconnected")
	}

	// Cancel wakes waiter cleanly.
	if err := ctrl.Reset(&InterleavePlan{Sessions: 2, Schedule: []int{0, 1}, BarrierTimeout: "10s"}); err != nil {
		t.Fatal(err)
	}
	_, _ = ctrl.RegisterSession(300)
	s1, _ = ctrl.RegisterSession(400)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		rel, to, step := ctrl.WaitTurn(ctx, s1, StmtWrite)
		ch <- outcome{rel, to, step}
	}()
	time.Sleep(25 * time.Millisecond)
	cancel()
	select {
	case got := <-ch:
		if got.released || got.timedOut {
			t.Fatalf("expected canceled waiter to return (false, false), got %+v", got)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("waiter did not wake on context cancel")
	}

	// Reset wakes waiter cleanly.
	if err := ctrl.Reset(&InterleavePlan{Sessions: 2, Schedule: []int{0, 1}, BarrierTimeout: "10s"}); err != nil {
		t.Fatal(err)
	}
	_, _ = ctrl.RegisterSession(500)
	s1, _ = ctrl.RegisterSession(600)
	go func() {
		rel, to, step := ctrl.WaitTurn(context.Background(), s1, StmtWrite)
		ch <- outcome{rel, to, step}
	}()
	time.Sleep(25 * time.Millisecond)
	if err := ctrl.Reset(nil); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ch:
		if !got.released || got.timedOut {
			t.Fatalf("expected reset to release waiter safely, got %+v", got)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("waiter did not wake on Reset")
	}
}

func TestInterleaveControllerMatchesAndRedaction(t *testing.T) {
	ctrl, err := NewInterleaveController(&InterleavePlan{
		ID:               "filter-plan",
		Sessions:         2,
		MatchKinds:       []string{"read", "write"},
		MatchSQLContains: "Secret_Accounts",
		Schedule:         []int{0, 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ctrl.Matches(StmtRead, "SELECT balance FROM secret_accounts WHERE id = 1") {
		t.Fatal("expected case-insensitive MatchSQLContains hit for READ")
	}
	if ctrl.Matches(StmtBegin, "BEGIN /* secret_accounts */") {
		t.Fatal("expected BEGIN to be excluded by match_kinds")
	}
	if ctrl.Matches(StmtRead, "SELECT 1 FROM orders") {
		t.Fatal("expected non-matching SQL to return false")
	}
	st := ctrl.Status()
	if st.Plan == nil || st.Plan.MatchSQLContains != "[REDACTED]" {
		t.Fatalf("expected redacted SQL filter in Status(), got %+v", st.Plan)
	}

	// Empty match_kinds tracks all five SQL statement kinds, excluding StmtOther.
	if err := ctrl.Reset(&InterleavePlan{Sessions: 2, Schedule: []int{0, 1}}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []StmtKind{StmtRead, StmtWrite, StmtBegin, StmtCommit, StmtRollback} {
		if !ctrl.Matches(k, "anything") {
			t.Fatalf("expected empty match_kinds to match %s", k)
		}
	}
	if ctrl.Matches(StmtOther, "SET search_path TO public") {
		t.Fatal("expected empty match_kinds not to match StmtOther")
	}
}

func TestProxyInterleaveControlAPIAuthAndGuards(t *testing.T) {
	fp := startFakePG(t)
	p, _ := startTestProxy(t, fp.ln.Addr().String(), Options{ControlToken: "ctrl-secret"})
	srv := httptest.NewServer(p.ControlHandler())
	defer srv.Close()

	// All 3 endpoints must reject unauthenticated calls with 401.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/interleave/status"},
		{http.MethodPost, "/interleave/plan"},
		{http.MethodPost, "/interleave/reset"},
	} {
		req, _ := http.NewRequest(tc.method, srv.URL+tc.path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s without token: want 401, got %d", tc.method, tc.path, resp.StatusCode)
		}
	}

	// Nil body guard on POST /interleave/plan and POST /interleave/reset via direct handler call.
	rec := httptest.NewRecorder()
	nilPlanReq := httptest.NewRequest(http.MethodPost, "/interleave/plan", nil)
	nilPlanReq.Header.Set("Authorization", "Bearer ctrl-secret")
	nilPlanReq.Body = nil
	p.ControlHandler().ServeHTTP(rec, nilPlanReq)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("nil POST /interleave/plan: want 400, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	nilResetReq := httptest.NewRequest(http.MethodPost, "/interleave/reset", nil)
	nilResetReq.Header.Set("Authorization", "Bearer ctrl-secret")
	nilResetReq.Body = nil
	p.ControlHandler().ServeHTTP(rec, nilResetReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("nil POST /interleave/reset: want 200, got %d", rec.Code)
	}

	doAuth := func(method, path, body string) *http.Response {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rd)
		req.Header.Set("Authorization", "Bearer ctrl-secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Unknown field and trailing data must be rejected with 400.
	for _, body := range []string{
		`{"sessions":2,"schedule":[0,1],"extra":true}`,
		`{"sessions":2,"schedule":[0,1]} {}`,
		`{"sessions":1,"schedule":[0]}`,
	} {
		resp := doAuth(http.MethodPost, "/interleave/plan", body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("POST /interleave/plan body=%q: want 400, got %d", body, resp.StatusCode)
		}
	}

	// Valid plan arms and redacts match_sql_contains in status and events.
	resp := doAuth(http.MethodPost, "/interleave/plan", `{"id":"api-plan","sessions":2,"match_kinds":["read","write"],"match_sql_contains":"private_ledger_tok","schedule":[0,1,0,1],"barrier_timeout":"2s"}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /interleave/plan valid: want 200, got %d (%s)", resp.StatusCode, string(raw))
	}
	var st InterleaveStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if !st.Armed || st.Plan == nil || st.Plan.ID != "api-plan" || st.Plan.MatchSQLContains != "[REDACTED]" {
		t.Fatalf("unexpected status after arming: %+v", st)
	}

	// GET /interleave/status matches armed state.
	stResp := doAuth(http.MethodGet, "/interleave/status", "")
	defer stResp.Body.Close()
	if stResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /interleave/status: want 200, got %d", stResp.StatusCode)
	}
	var st2 InterleaveStatus
	if err := json.NewDecoder(stResp.Body).Decode(&st2); err != nil {
		t.Fatal(err)
	}
	if !st2.Armed || st2.NextStep != 0 || len(st2.Executed) != 0 {
		t.Fatalf("unexpected GET /interleave/status: %+v", st2)
	}

	// Reset with unknown field rejected.
	badReset := doAuth(http.MethodPost, "/interleave/reset", `{"unknown":1}`)
	_ = badReset.Body.Close()
	if badReset.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /interleave/reset unknown field: want 400, got %d", badReset.StatusCode)
	}

	// Reset with {"plan": null} disarms cleanly.
	disarmResp := doAuth(http.MethodPost, "/interleave/reset", `{"plan":null}`)
	defer disarmResp.Body.Close()
	if disarmResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /interleave/reset disarm: want 200, got %d", disarmResp.StatusCode)
	}
	var st3 InterleaveStatus
	if err := json.NewDecoder(disarmResp.Body).Decode(&st3); err != nil {
		t.Fatal(err)
	}
	if st3.Armed || st3.Plan != nil {
		t.Fatalf("expected disarmed status, got %+v", st3)
	}

	evRaw, _ := json.Marshal(p.Events())
	if strings.Contains(string(evRaw), "private_ledger_tok") {
		t.Fatalf("raw match_sql_contains leaked into proxy events: %s", string(evRaw))
	}
}

func TestProxyInterleaveExtendedQueryAndFailOnTimeout(t *testing.T) {
	fp := startFakePG(t)
	p, addr := startTestProxy(t, fp.ln.Addr().String(), Options{
		Interleave: &InterleavePlan{
			ID:               "ext-query-plan",
			Sessions:         2,
			MatchKinds:       []string{"read"},
			MatchSQLContains: "secret_col_filter",
			Schedule:         []int{0, 1},
			BarrierTimeout:   "2s",
		},
	})
	c0, br0, _ := dialAndAuth(t, addr, false, false)
	defer c0.Close()
	c1, br1, _ := dialAndAuth(t, addr, false, false)
	defer c1.Close()

	runExt := func(c net.Conn, br *bufio.Reader, name, sql string) error {
		var buf []byte
		buf, _ = (&pgproto3.Parse{Name: name, Query: sql}).Encode(buf)
		buf, _ = (&pgproto3.Bind{PreparedStatement: name}).Encode(buf)
		buf, _ = (&pgproto3.Execute{}).Encode(buf)
		buf, _ = (&pgproto3.Sync{}).Encode(buf)
		if _, err := c.Write(buf); err != nil {
			return err
		}
		for {
			f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
			if err != nil {
				return err
			}
			if f.Type == 'Z' {
				return nil
			}
		}
	}

	errCh := make(chan error, 2)
	// Start slot 1 first so it must wait at the extended-query barrier for slot 0.
	go func() { errCh <- runExt(c1, br1, "q1", "SELECT secret_col_filter FROM accounts WHERE id = 1") }()
	time.Sleep(30 * time.Millisecond)
	go func() { errCh <- runExt(c0, br0, "q0", "SELECT secret_col_filter FROM accounts WHERE id = 1") }()
	for i := 0; i < 2; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("extended query failed: %v", err)
		}
	}
	st := p.interleave.Load().Status()
	if !st.Completed || !reflect.DeepEqual(st.Executed, []int{0, 1}) {
		t.Fatalf("unexpected extended-query interleave status: %+v", st)
	}
	evRaw, _ := json.Marshal(p.Events())
	evText := string(evRaw)
	for _, wantEv := range []string{"interleave_barrier_hit", "interleave_released", "interleave_schedule_completed"} {
		if !strings.Contains(evText, wantEv) {
			t.Fatalf("missing expected event %q in %s", wantEv, evText)
		}
	}
	if strings.Contains(evText, "secret_col_filter") || strings.Contains(evText, "accounts") {
		t.Fatalf("raw SQL leaked in events: %s", evText)
	}

	// Verify FailOnTimeout: true closes client socket cleanly and emits interleave_timeout.
	fp2 := startFakePG(t)
	p2, addr2 := startTestProxy(t, fp2.ln.Addr().String(), Options{
		Interleave: &InterleavePlan{
			ID:             "timeout-drop",
			Sessions:       2,
			MatchKinds:     []string{"read"},
			Schedule:       []int{0, 1},
			BarrierTimeout: "80ms",
			FailOnTimeout:  true,
		},
	})
	_ = p2
	tc0, _, _ := dialAndAuth(t, addr2, false, false)
	defer tc0.Close()
	tc1, tbr1, _ := dialAndAuth(t, addr2, false, false)
	defer tc1.Close()

	q, _ := (&pgproto3.Query{String: "SELECT 1"}).Encode(nil)
	_, _ = tc1.Write(q)
	if _, err := ReadTypedFrame(tbr1, DefaultMaxMessageBytes); err == nil {
		t.Fatal("expected FailOnTimeout to close waiting client socket")
	}
	if !hasEventType(p2.Events(), "interleave_timeout") {
		t.Fatalf("expected interleave_timeout event, got %+v", p2.Events())
	}
}

type balancePG struct {
	ln      net.Listener
	mu      sync.Mutex
	balance int
	wg      sync.WaitGroup
}

func startBalancePG(t *testing.T, initial int) *balancePG {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bp := &balancePG{ln: ln, balance: initial}
	bp.wg.Add(1)
	go func() {
		defer bp.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			bp.wg.Add(1)
			go func(conn net.Conn) {
				defer bp.wg.Done()
				defer conn.Close()
				bp.handleConn(conn)
			}(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		bp.wg.Wait()
	})
	return bp
}

func (bp *balancePG) setBalance(v int) {
	bp.mu.Lock()
	bp.balance = v
	bp.mu.Unlock()
}

func (bp *balancePG) getBalance() int {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	return bp.balance
}

func (bp *balancePG) handleConn(conn net.Conn) {
	br := bufio.NewReader(conn)
	if _, err := ReadStartupFrame(br, DefaultMaxStartupBytes); err != nil {
		return
	}
	okMsg, _ := (&pgproto3.AuthenticationOk{}).Encode(nil)
	keyMsg, _ := (&pgproto3.BackendKeyData{ProcessID: 1001, SecretKey: bytes.Repeat([]byte{0x42}, 32)}).Encode(nil)
	rfq, _ := (&pgproto3.ReadyForQuery{TxStatus: 'I'}).Encode(nil)
	if _, err := conn.Write(append(append(okMsg, keyMsg...), rfq...)); err != nil {
		return
	}
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			return
		}
		if f.Type == 'X' {
			return
		}
		if f.Type != 'Q' {
			continue
		}
		var q pgproto3.Query
		if err := q.Decode(f.Body); err != nil {
			return
		}
		upper := strings.ToUpper(strings.TrimSpace(q.String))
		var out []byte
		switch {
		case strings.HasPrefix(upper, "SELECT"):
			bal := bp.getBalance()
			out, _ = (&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("balance"), DataTypeOID: 23, DataTypeSize: 4, Format: 0}}}).Encode(out)
			out, _ = (&pgproto3.DataRow{Values: [][]byte{[]byte(strconv.Itoa(bal))}}).Encode(out)
			out, _ = (&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")}).Encode(out)
		case strings.HasPrefix(upper, "UPDATE"):
			idx := strings.Index(upper, "BALANCE = ")
			if idx >= 0 {
				numStr := strings.Fields(q.String[idx+len("BALANCE = "):])[0]
				if v, err := strconv.Atoi(numStr); err == nil {
					bp.setBalance(v)
				}
			}
			out, _ = (&pgproto3.CommandComplete{CommandTag: []byte("UPDATE 1")}).Encode(out)
		default:
			out, _ = (&pgproto3.CommandComplete{CommandTag: []byte("OK")}).Encode(out)
		}
		out, _ = (&pgproto3.ReadyForQuery{TxStatus: 'I'}).Encode(out)
		if _, err := conn.Write(out); err != nil {
			return
		}
	}
}

func dialBalanceClient(t *testing.T, addr string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	sm, _ := (&pgproto3.StartupMessage{
		ProtocolVersion: pgproto3.ProtocolVersion32,
		Parameters:      map[string]string{"user": "app", "database": "ledger"},
	}).Encode(nil)
	if _, err := c.Write(sm); err != nil {
		t.Fatal(err)
	}
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			t.Fatal(err)
		}
		if f.Type == 'Z' {
			return c, br
		}
	}
}

func runBalanceDebit(c net.Conn, br *bufio.Reader, delta int) error {
	q, _ := (&pgproto3.Query{String: "SELECT balance FROM accounts WHERE id = 1"}).Encode(nil)
	if _, err := c.Write(q); err != nil {
		return err
	}
	bal := 0
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			return err
		}
		if f.Type == 'D' {
			var dr pgproto3.DataRow
			if err := dr.Decode(f.Body); err != nil {
				return err
			}
			bal, err = strconv.Atoi(string(dr.Values[0]))
			if err != nil {
				return err
			}
		}
		if f.Type == 'Z' {
			break
		}
	}
	upd := fmt.Sprintf("UPDATE accounts SET balance = %d WHERE id = 1", bal-delta)
	q, _ = (&pgproto3.Query{String: upd}).Encode(nil)
	if _, err := c.Write(q); err != nil {
		return err
	}
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			return err
		}
		if f.Type == 'Z' {
			return nil
		}
	}
}

func TestProxyInterleaveLostUpdateReplayEndToEnd(t *testing.T) {
	bp := startBalancePG(t, 100)
	p, addr := startTestProxy(t, bp.ln.Addr().String(), Options{
		ControlToken: "e2e-tok",
	})
	ctrlSrv := httptest.NewServer(p.ControlHandler())
	defer ctrlSrv.Close()

	runSchedule := func(id string, sched []int, wantBalance int) {
		t.Helper()
		bp.setBalance(100)

		payload, _ := json.Marshal(InterleavePlan{
			ID:               id,
			Sessions:         2,
			MatchKinds:       []string{"read", "write"},
			MatchSQLContains: "accounts",
			Schedule:         sched,
			BarrierTimeout:   "5s",
			FailOnTimeout:    true,
		})
		req, _ := http.NewRequest(http.MethodPost, ctrlSrv.URL+"/interleave/plan", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer e2e-tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("arm plan %s failed: HTTP %d", id, resp.StatusCode)
		}

		// Connect slot 0 first, then slot 1.
		c0, br0 := dialBalanceClient(t, addr)
		defer c0.Close()
		c1, br1 := dialBalanceClient(t, addr)
		defer c1.Close()

		// Launch both debit transactions concurrently (starting s1 slightly early to verify gating!).
		errCh := make(chan error, 2)
		go func() { errCh <- runBalanceDebit(c1, br1, 10) }()
		time.Sleep(15 * time.Millisecond)
		go func() { errCh <- runBalanceDebit(c0, br0, 10) }()

		for i := 0; i < 2; i++ {
			if err := <-errCh; err != nil {
				t.Fatalf("schedule %s debit error: %v", id, err)
			}
		}

		if got := bp.getBalance(); got != wantBalance {
			t.Fatalf("schedule %s %v: want final balance %d, got %d", id, sched, wantBalance, got)
		}
		st := p.interleave.Load().Status()
		if !st.Completed || st.TimedOut || !reflect.DeepEqual(st.Executed, sched) {
			t.Fatalf("schedule %s unexpected status: %+v", id, st)
		}
	}

	// Repeat both schedules multiple times to prove exact determinism, not timing luck.
	for iter := 0; iter < 5; iter++ {
		runSchedule(fmt.Sprintf("serial-%d", iter), []int{0, 0, 1, 1}, 80)
		runSchedule(fmt.Sprintf("lost-update-%d", iter), []int{0, 1, 0, 1}, 90)
	}

	// Verify redacted events emitted and zero raw SQL leaked.
	evRaw, _ := json.Marshal(p.Events())
	evText := string(evRaw)
	for _, wantEv := range []string{"interleave_plan_armed", "interleave_barrier_hit", "interleave_released", "interleave_schedule_completed"} {
		if !strings.Contains(evText, wantEv) {
			t.Fatalf("expected event %q in proxy events", wantEv)
		}
	}
	for _, forbid := range []string{"SELECT balance", "UPDATE accounts", "accounts", "WHERE id = 1"} {
		if strings.Contains(evText, forbid) {
			t.Fatalf("raw SQL text %q leaked in proxy events", forbid)
		}
	}
}
