package postgres

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

type fakePG struct {
	ln           net.Listener
	mu           sync.Mutex
	committed    atomic.Int32
	rolledBack   atomic.Int32
	cancelSeen   chan pgproto3.CancelRequest
	pwSeen       bool
	secretKey    []byte
	protoVersion uint32
	sendCopyIn   bool
	errOnFirst   bool
	wg           sync.WaitGroup
}

func startFakePG(t *testing.T, opts ...func(*fakePG)) *fakePG {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fp := &fakePG{
		ln:           ln,
		cancelSeen:   make(chan pgproto3.CancelRequest, 4),
		secretKey:    bytes.Repeat([]byte{0xAB}, 32), // 256-bit Protocol 3.2 cancel key
		protoVersion: pgproto3.ProtocolVersion32,
	}
	for _, fn := range opts {
		fn(fp)
	}
	fp.wg.Add(1)
	go func() {
		defer fp.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			fp.wg.Add(1)
			go func(conn net.Conn) {
				defer fp.wg.Done()
				defer conn.Close()
				fp.handleConn(conn)
			}(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		fp.wg.Wait()
	})
	return fp
}

func (fp *fakePG) handleConn(conn net.Conn) {
	br := bufio.NewReader(conn)
	sf, err := ReadStartupFrame(br, DefaultMaxStartupBytes)
	if err != nil {
		return
	}
	if sf.Code == CancelRequestCode {
		var cr pgproto3.CancelRequest
		if err := cr.Decode(sf.Raw[4:]); err == nil {
			fp.cancelSeen <- cr
		}
		return
	}
	// Request cleartext auth so tests can confirm proxy never logs password.
	out, _ := (&pgproto3.AuthenticationCleartextPassword{}).Encode(nil)
	if _, err := conn.Write(out); err != nil {
		return
	}
	pf, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
	if err != nil || pf.Type != 'p' {
		return
	}
	fp.mu.Lock()
	fp.pwSeen = true
	fp.mu.Unlock()

	okMsg, _ := (&pgproto3.AuthenticationOk{}).Encode(nil)
	keyMsg, _ := (&pgproto3.BackendKeyData{ProcessID: 4242, SecretKey: fp.secretKey}).Encode(nil)
	rfq, _ := (&pgproto3.ReadyForQuery{TxStatus: 'I'}).Encode(nil)
	if _, err := conn.Write(append(append(okMsg, keyMsg...), rfq...)); err != nil {
		return
	}

	txStatus := byte('I')
	sentErr := false
	inExtendedErr := false
	stmts := map[string]string{}
	portals := map[string]string{}

	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			return
		}
		switch f.Type {
		case 'X':
			return
		case 'Q':
			var q pgproto3.Query
			if err := q.Decode(f.Body); err != nil {
				return
			}
			if fp.sendCopyIn {
				msg, _ := (&pgproto3.CopyInResponse{OverallFormat: 0}).Encode(nil)
				_, _ = conn.Write(msg)
				return
			}
			for _, kind := range ClassifySQL(q.String) {
				tag := "SELECT 1"
				switch kind {
				case StmtBegin:
					txStatus = 'T'
					tag = "BEGIN"
				case StmtWrite:
					tag = "INSERT 0 1"
				case StmtCommit:
					fp.committed.Add(1)
					txStatus = 'I'
					tag = "COMMIT"
				case StmtRollback:
					fp.rolledBack.Add(1)
					txStatus = 'I'
					tag = "ROLLBACK"
				case StmtOther:
					if strings.Contains(strings.ToUpper(q.String), "ROLLBACK") {
						tag = "ROLLBACK"
					}
				}
				cc, _ := (&pgproto3.CommandComplete{CommandTag: []byte(tag)}).Encode(nil)
				if _, err := conn.Write(cc); err != nil {
					return
				}
			}
			rfq, _ = (&pgproto3.ReadyForQuery{TxStatus: txStatus}).Encode(nil)
			if _, err := conn.Write(rfq); err != nil {
				return
			}
		case 'P':
			if inExtendedErr {
				continue
			}
			var p pgproto3.Parse
			if err := p.Decode(f.Body); err != nil {
				return
			}
			stmts[p.Name] = p.Query
			pc, _ := (&pgproto3.ParseComplete{}).Encode(nil)
			_, _ = conn.Write(pc)
		case 'B':
			if inExtendedErr {
				continue
			}
			var b pgproto3.Bind
			if err := b.Decode(f.Body); err != nil {
				return
			}
			portals[b.DestinationPortal] = stmts[b.PreparedStatement]
			bc, _ := (&pgproto3.BindComplete{}).Encode(nil)
			_, _ = conn.Write(bc)
		case 'E':
			if inExtendedErr {
				continue
			}
			var e pgproto3.Execute
			if err := e.Decode(f.Body); err != nil {
				return
			}
			if fp.errOnFirst && !sentErr {
				sentErr = true
				inExtendedErr = true
				er, _ := (&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42P01", Message: "boom"}).Encode(nil)
				_, _ = conn.Write(er)
				continue
			}
			kinds := ClassifySQL(portals[e.Portal])
			tag := "SELECT 1"
			if len(kinds) > 0 {
				switch kinds[0] {
				case StmtBegin:
					txStatus = 'T'
					tag = "BEGIN"
				case StmtWrite:
					tag = "INSERT 0 1"
				case StmtCommit:
					fp.committed.Add(1)
					txStatus = 'I'
					tag = "COMMIT"
				case StmtRollback:
					fp.rolledBack.Add(1)
					txStatus = 'I'
					tag = "ROLLBACK"
				}
			}
			cc, _ := (&pgproto3.CommandComplete{CommandTag: []byte(tag)}).Encode(nil)
			_, _ = conn.Write(cc)
		case 'S':
			inExtendedErr = false
			rfq, _ = (&pgproto3.ReadyForQuery{TxStatus: txStatus}).Encode(nil)
			_, _ = conn.Write(rfq)
		case 'C':
			cc, _ := (&pgproto3.CloseComplete{}).Encode(nil)
			_, _ = conn.Write(cc)
		case 'F':
			return
		}
	}
}

func startTestProxy(t *testing.T, upstream string, opts Options) (*Proxy, string) {
	t.Helper()
	opts.UpstreamAddr = upstream
	if opts.RunID == "" {
		opts.RunID = "run-pg-test"
	}
	p, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = p.Serve(ln) }()
	t.Cleanup(func() {
		_ = ln.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = p.Shutdown(ctx)
	})
	return p, ln.Addr().String()
}

func dialAndAuth(t *testing.T, addr string, sendSSL, sendGSS bool) (net.Conn, *bufio.Reader, pgproto3.BackendKeyData) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	if sendSSL {
		b, _ := (&pgproto3.SSLRequest{}).Encode(nil)
		if _, err := c.Write(b); err != nil {
			t.Fatal(err)
		}
		reply, err := br.ReadByte()
		if err != nil || reply != 'N' {
			t.Fatalf("expected SSLRequest reply 'N', got %q err=%v", reply, err)
		}
	}
	if sendGSS {
		b, _ := (&pgproto3.GSSEncRequest{}).Encode(nil)
		if _, err := c.Write(b); err != nil {
			t.Fatal(err)
		}
		reply, err := br.ReadByte()
		if err != nil || reply != 'N' {
			t.Fatalf("expected GSSEncRequest reply 'N', got %q err=%v", reply, err)
		}
	}

	sm, _ := (&pgproto3.StartupMessage{
		ProtocolVersion: pgproto3.ProtocolVersion32,
		Parameters:      map[string]string{"user": "checkout_app", "database": "checkout_db"},
	}).Encode(nil)
	if _, err := c.Write(sm); err != nil {
		t.Fatal(err)
	}

	// Read AuthCleartextPassword
	f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
	if err != nil || f.Type != 'R' {
		t.Fatalf("expected auth challenge, got %v err=%v", f.Type, err)
	}
	pw, _ := (&pgproto3.PasswordMessage{Password: "super_secret_db_pw"}).Encode(nil)
	if _, err := c.Write(pw); err != nil {
		t.Fatal(err)
	}

	var bkd pgproto3.BackendKeyData
	for {
		f, err = ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			t.Fatalf("read startup response: %v", err)
		}
		switch f.Type {
		case 'K':
			if err := bkd.Decode(f.Body); err != nil {
				t.Fatal(err)
			}
		case 'Z':
			return c, br, bkd
		}
	}
}

func TestProxyProtocol32SSLGSSCancelAndSecretRedaction(t *testing.T) {
	fp := startFakePG(t)
	p, addr := startTestProxy(t, fp.ln.Addr().String(), Options{ControlToken: "tok-1"})

	c, br, bkd := dialAndAuth(t, addr, true, true)
	if bkd.ProcessID != 4242 || !bytes.Equal(bkd.SecretKey, fp.secretKey) {
		t.Fatalf("Protocol 3.2 BackendKeyData corrupted: pid=%d keyLen=%d", bkd.ProcessID, len(bkd.SecretKey))
	}

	// Send CancelRequest on a separate connection with the 256-bit key.
	cc, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cancelBytes, err := (&pgproto3.CancelRequest{ProcessID: bkd.ProcessID, SecretKey: bkd.SecretKey}).Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = cc.Write(cancelBytes)
	_ = cc.Close()

	select {
	case got := <-fp.cancelSeen:
		if got.ProcessID != 4242 || !bytes.Equal(got.SecretKey, fp.secretKey) {
			t.Fatalf("CancelRequest corrupted upstream: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CancelRequest never reached upstream PG")
	}

	// Simple query containing literal 'COMMIT' must NOT be treated as a commit boundary.
	q, _ := (&pgproto3.Query{String: "SELECT 'COMMIT'; /* COMMIT */"}).Encode(nil)
	_, _ = c.Write(q)
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			t.Fatal(err)
		}
		if f.Type == 'Z' {
			break
		}
	}
	term, _ := (&pgproto3.Terminate{}).Encode(nil)
	_, _ = c.Write(term)
	_ = c.Close()

	if fp.committed.Load() != 0 {
		t.Fatalf("unexpected commit count: %d", fp.committed.Load())
	}

	raw, _ := json.Marshal(p.Events())
	text := string(raw)
	secretHex := hex.EncodeToString(fp.secretKey)
	if strings.Contains(text, "super_secret_db_pw") || strings.Contains(strings.ToLower(text), strings.ToLower(secretHex)) {
		t.Fatalf("DB password or CancelRequest secret key leaked in events: %s", text)
	}
	if strings.Contains(text, "after_commit_before_ack") {
		t.Fatalf("string literal/comment falsely triggered commit event: %s", text)
	}
}

func TestProxyC05BeforeCommitPreventsCommit(t *testing.T) {
	fp := startFakePG(t)
	_, addr := startTestProxy(t, fp.ln.Addr().String(), Options{
		Rules: []FaultRule{{
			ID:         "c05",
			Event:      "before_commit",
			Action:     "close_connection",
			Occurrence: 1,
		}},
	})
	c, br, _ := dialAndAuth(t, addr, false, false)
	defer c.Close()

	for _, sql := range []string{"BEGIN", "INSERT INTO orders VALUES (1)"} {
		q, _ := (&pgproto3.Query{String: sql}).Encode(nil)
		_, _ = c.Write(q)
		for {
			f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
			if err != nil {
				t.Fatalf("sql %q failed unexpectedly: %v", sql, err)
			}
			if f.Type == 'Z' {
				break
			}
		}
	}
	commitQ, _ := (&pgproto3.Query{String: "COMMIT"}).Encode(nil)
	_, _ = c.Write(commitQ)
	if _, err := ReadTypedFrame(br, DefaultMaxMessageBytes); err == nil {
		t.Fatal("expected disconnect on C05 before_commit")
	}
	time.Sleep(30 * time.Millisecond)
	if fp.committed.Load() != 0 {
		t.Fatalf("C05 before_commit allowed COMMIT to reach upstream PG (committed=%d)", fp.committed.Load())
	}
}

func TestProxyC06AfterCommitSuppressesAckAfterPGCommits(t *testing.T) {
	fp := startFakePG(t)
	p, addr := startTestProxy(t, fp.ln.Addr().String(), Options{
		StartDisarmed: true,
		Rules: []FaultRule{{
			ID:         "c06",
			Event:      "after_commit_before_ack",
			Action:     "drop_response",
			Occurrence: 1,
		}},
	})
	c, br, _ := dialAndAuth(t, addr, false, false)
	defer c.Close()

	// Startup migration commit while disarmed MUST succeed and NOT consume occurrence: 1.
	for _, sql := range []string{"BEGIN", "COMMIT"} {
		q, _ := (&pgproto3.Query{String: sql}).Encode(nil)
		_, _ = c.Write(q)
		for {
			f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
			if err != nil {
				t.Fatalf("disarmed startup %q should pass, got err=%v", sql, err)
			}
			if f.Type == 'Z' {
				break
			}
		}
	}
	if fp.committed.Load() != 1 {
		t.Fatalf("expected startup commit to succeed, got %d", fp.committed.Load())
	}

	p.Arm()

	// Extended-query pipeline: Parse + Bind + Execute + Sync for BEGIN, INSERT, COMMIT.
	runExt := func(name, sql string) error {
		var buf []byte
		buf, _ = (&pgproto3.Parse{Name: name, Query: sql}).Encode(buf)
		buf, _ = (&pgproto3.Bind{DestinationPortal: "", PreparedStatement: name}).Encode(buf)
		buf, _ = (&pgproto3.Execute{Portal: ""}).Encode(buf)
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
	if err := runExt("s1", "BEGIN"); err != nil {
		t.Fatalf("ext BEGIN failed: %v", err)
	}
	if err := runExt("s2", "INSERT INTO orders VALUES (1)"); err != nil {
		t.Fatalf("ext INSERT failed: %v", err)
	}
	if err := runExt("s3", "COMMIT"); err == nil {
		t.Fatal("expected C06 after_commit_before_ack to suppress COMMIT ack and close connection")
	}
	if fp.committed.Load() != 2 {
		t.Fatalf("PG must have committed tx #2 BEFORE proxy suppressed ack, got committed=%d", fp.committed.Load())
	}
}

func TestProxyExtendedPipelineErrorResync(t *testing.T) {
	fp := startFakePG(t, func(f *fakePG) { f.errOnFirst = true })
	_, addr := startTestProxy(t, fp.ln.Addr().String(), Options{
		Rules: []FaultRule{{
			ID:         "c06-after-err",
			Event:      "after_commit_before_ack",
			Action:     "close_connection",
			Occurrence: 1,
		}},
	})
	c, br, _ := dialAndAuth(t, addr, false, false)
	defer c.Close()

	// Pipeline 1: fails on first Execute; second Execute (COMMIT) in same Sync epoch must be skipped by PG & proxy FIFO!
	var buf []byte
	buf, _ = (&pgproto3.Parse{Name: "p1", Query: "INSERT INTO missing VALUES (1)"}).Encode(buf)
	buf, _ = (&pgproto3.Bind{PreparedStatement: "p1"}).Encode(buf)
	buf, _ = (&pgproto3.Execute{}).Encode(buf)
	buf, _ = (&pgproto3.Parse{Name: "p2", Query: "COMMIT"}).Encode(buf)
	buf, _ = (&pgproto3.Bind{PreparedStatement: "p2"}).Encode(buf)
	buf, _ = (&pgproto3.Execute{}).Encode(buf)
	buf, _ = (&pgproto3.Sync{}).Encode(buf)
	_, _ = c.Write(buf)
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			t.Fatalf("pipeline 1 read error: %v", err)
		}
		if f.Type == 'Z' {
			break
		}
	}
	if fp.committed.Load() != 0 {
		t.Fatalf("errored pipeline should not commit, got %d", fp.committed.Load())
	}

	// Pipeline 2: open a real transaction, then COMMIT must still trigger C06 accurately (FIFO stayed synchronized!).
	buf = nil
	buf, _ = (&pgproto3.Parse{Name: "p3b", Query: "BEGIN"}).Encode(buf)
	buf, _ = (&pgproto3.Bind{PreparedStatement: "p3b"}).Encode(buf)
	buf, _ = (&pgproto3.Execute{}).Encode(buf)
	buf, _ = (&pgproto3.Parse{Name: "p3", Query: "COMMIT"}).Encode(buf)
	buf, _ = (&pgproto3.Bind{PreparedStatement: "p3"}).Encode(buf)
	buf, _ = (&pgproto3.Execute{}).Encode(buf)
	buf, _ = (&pgproto3.Sync{}).Encode(buf)
	_, _ = c.Write(buf)
	gotClosed := false
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			gotClosed = true
			break
		}
		if f.Type == 'Z' {
			break
		}
	}
	if !gotClosed || fp.committed.Load() != 1 {
		t.Fatalf("expected FIFO resync so pipeline 2 triggers C06 (gotClosed=%v committed=%d)", gotClosed, fp.committed.Load())
	}
}

func TestProxyRejectsUnsupportedCopyAndFunctionCall(t *testing.T) {
	fpCopy := startFakePG(t, func(f *fakePG) { f.sendCopyIn = true })
	pCopy, addrCopy := startTestProxy(t, fpCopy.ln.Addr().String(), Options{})
	c, br, _ := dialAndAuth(t, addrCopy, false, false)
	q, _ := (&pgproto3.Query{String: "COPY t FROM STDIN"}).Encode(nil)
	_, _ = c.Write(q)
	if _, err := ReadTypedFrame(br, DefaultMaxMessageBytes); err == nil {
		t.Fatal("expected proxy to close connection explicitly on unsupported COPY mode")
	}
	_ = c.Close()
	if !hasEventType(pCopy.Events(), "unsupported_protocol_mode") {
		t.Fatalf("expected unsupported_protocol_mode event for COPY, got %+v", pCopy.Events())
	}

	fpFn := startFakePG(t)
	pFn, addrFn := startTestProxy(t, fpFn.ln.Addr().String(), Options{})
	c2, br2, _ := dialAndAuth(t, addrFn, false, false)
	var fnMsg [9]byte
	fnMsg[0] = 'F'
	binary.BigEndian.PutUint32(fnMsg[1:5], 8)
	binary.BigEndian.PutUint32(fnMsg[5:9], 1)
	_, _ = c2.Write(fnMsg[:])
	if _, err := ReadTypedFrame(br2, DefaultMaxMessageBytes); err == nil {
		t.Fatal("expected proxy to close connection explicitly on unsupported FunctionCall")
	}
	_ = c2.Close()
	if !hasEventType(pFn.Events(), "unsupported_protocol_mode") {
		t.Fatalf("expected unsupported_protocol_mode event for FunctionCall, got %+v", pFn.Events())
	}
}

func TestProxyControlAuthAndHoldForTrigger(t *testing.T) {
	fp := startFakePG(t)
	p, addr := startTestProxy(t, fp.ln.Addr().String(), Options{
		ControlToken: "secret-ctrl",
		Rules: []FaultRule{{
			ID:          "c06-hold",
			Event:       "after_commit_before_ack",
			Action:      "hold_for_trigger",
			Occurrence:  1,
			HoldTimeout: "5s",
		}},
	})
	ctrlSrv := httptest.NewServer(p.ControlHandler())
	defer ctrlSrv.Close()

	// Unauthenticated control requests must return 401.
	resp, err := http.Get(ctrlSrv.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	c, br, _ := dialAndAuth(t, addr, false, false)
	defer c.Close()

	clientErr := make(chan error, 1)
	go func() {
		q, _ := (&pgproto3.Query{String: "BEGIN; COMMIT"}).Encode(nil)
		_, _ = c.Write(q)
		for {
			f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
			if err != nil {
				clientErr <- err
				return
			}
			if f.Type == 'Z' {
				clientErr <- nil
				return
			}
		}
	}()

	req, _ := http.NewRequest(http.MethodGet, ctrlSrv.URL+"/trigger/wait?timeout=2s", nil)
	req.Header.Set("Authorization", "Bearer secret-ctrl")
	wResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer wResp.Body.Close()
	if wResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /trigger/wait, got %d", wResp.StatusCode)
	}
	var trig struct {
		TriggerID string `json:"trigger_id"`
	}
	if err := json.NewDecoder(wResp.Body).Decode(&trig); err != nil || trig.TriggerID == "" {
		t.Fatalf("invalid trigger event: %+v err=%v", trig, err)
	}
	if fp.committed.Load() != 1 {
		t.Fatalf("PG must have committed while ack is held, got %d", fp.committed.Load())
	}

	// Release with drop=true.
	relBody, _ := json.Marshal(map[string]any{"trigger_id": trig.TriggerID, "drop": true})
	relReq, _ := http.NewRequest(http.MethodPost, ctrlSrv.URL+"/trigger/release", bytes.NewReader(relBody))
	relReq.Header.Set("Authorization", "Bearer secret-ctrl")
	relResp, err := http.DefaultClient.Do(relReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = relResp.Body.Close()
	if relResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /trigger/release, got %d", relResp.StatusCode)
	}

	select {
	case err := <-clientErr:
		if err == nil {
			t.Fatal("expected held client socket to drop after release(drop=true)")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("held client goroutine did not unblock")
	}

	// Ensure /arm works via authenticated POST.
	armReq, _ := http.NewRequest(http.MethodPost, ctrlSrv.URL+"/arm", nil)
	armReq.Header.Set("Authorization", "Bearer secret-ctrl")
	armResp, err := http.DefaultClient.Do(armReq)
	if err != nil || armResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /arm, got resp=%v err=%v", armResp, err)
	}
	_ = armResp.Body.Close()

	// Empty {} release body missing explicit "drop" boolean must be rejected (400).
	badRel, _ := http.NewRequest(http.MethodPost, ctrlSrv.URL+"/trigger/release", bytes.NewReader([]byte(`{}`)))
	badRel.Header.Set("Authorization", "Bearer secret-ctrl")
	badResp, err := http.DefaultClient.Do(badRel)
	if err != nil || badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing drop field, got resp=%v err=%v", badResp, err)
	}
	_ = badResp.Body.Close()
}

func TestProxySavepointNotCountedAsTxRollbackAndBatchedWriteTriggers(t *testing.T) {
	fp := startFakePG(t)
	p, addr := startTestProxy(t, fp.ln.Addr().String(), Options{
		Rules: []FaultRule{{
			ID:         "c04-batch",
			Event:      "after_write_before_commit",
			Action:     "notify_only",
			Occurrence: 1,
		}},
	})
	c, br, _ := dialAndAuth(t, addr, false, false)
	defer c.Close()

	// 1. Batched simple query: BEGIN; INSERT; ROLLBACK TO SAVEPOINT; COMMIT;
	q, _ := (&pgproto3.Query{String: "BEGIN; INSERT INTO orders VALUES (1); ROLLBACK TO SAVEPOINT sp1; COMMIT;"}).Encode(nil)
	_, _ = c.Write(q)
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			t.Fatalf("batched query failed: %v", err)
		}
		if f.Type == 'Z' {
			break
		}
	}
	stats := p.Stats()
	if stats.RollbacksSeen != 0 {
		t.Fatalf("ROLLBACK TO SAVEPOINT must not increment RollbacksSeen, got %d", stats.RollbacksSeen)
	}
	if stats.TriggeredFaults != 1 {
		t.Fatalf("expected after_write_before_commit to fire in batched BEGIN;INSERT;COMMIT, got triggered=%d", stats.TriggeredFaults)
	}
}

func TestProxyErroredEpochDoesNotFireExecuteAndKeepsStatements(t *testing.T) {
	fp := startFakePG(t, func(f *fakePG) { f.errOnFirst = true })
	p, addr := startTestProxy(t, fp.ln.Addr().String(), Options{
		Rules: []FaultRule{{
			ID:         "c05-err-guard",
			Event:      "before_commit",
			Action:     "notify_only",
			Occurrence: 1,
		}},
	})
	c, br, _ := dialAndAuth(t, addr, false, false)
	defer c.Close()

	// First Parse/Bind/Execute errs on server; send a second pipelined Execute("COMMIT") after waiting
	// so server ErrorResponse arrives while client is still in the same Sync epoch.
	var p1 []byte
	p1, _ = (&pgproto3.Parse{Name: "s1", Query: "INSERT INTO missing VALUES (1)"}).Encode(p1)
	p1, _ = (&pgproto3.Bind{PreparedStatement: "s1"}).Encode(p1)
	p1, _ = (&pgproto3.Execute{}).Encode(p1)
	_, _ = c.Write(p1)
	// Read ErrorResponse directly before sending COMMIT + Sync.
	f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
	if err != nil || f.Type != '1' {
		t.Fatalf("expected ParseComplete, got %v err=%v", f.Type, err)
	}
	f, err = ReadTypedFrame(br, DefaultMaxMessageBytes)
	if err != nil || f.Type != '2' {
		t.Fatalf("expected BindComplete, got %v err=%v", f.Type, err)
	}
	f, err = ReadTypedFrame(br, DefaultMaxMessageBytes)
	if err != nil || f.Type != 'E' {
		t.Fatalf("expected ErrorResponse, got %v err=%v", f.Type, err)
	}

	// Now send COMMIT + Close("s1") + Sync inside the errored epoch: must NOT trigger before_commit!
	var p2 []byte
	p2, _ = (&pgproto3.Parse{Name: "sc", Query: "COMMIT"}).Encode(p2)
	p2, _ = (&pgproto3.Bind{PreparedStatement: "sc"}).Encode(p2)
	p2, _ = (&pgproto3.Execute{}).Encode(p2)
	p2, _ = (&pgproto3.Sync{}).Encode(p2)
	_, _ = c.Write(p2)
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			t.Fatalf("sync drain failed: %v", err)
		}
		if f.Type == 'Z' {
			break
		}
	}
	if p.Stats().TriggeredFaults != 0 {
		t.Fatalf("errored epoch Execute(COMMIT) falsely fired before_commit! stats=%+v", p.Stats())
	}
}

func TestProxyParseCloseReParsePreservesOrder(t *testing.T) {
	fp := startFakePG(t)
	p, addr := startTestProxy(t, fp.ln.Addr().String(), Options{
		Rules: []FaultRule{{
			ID:         "c05-reparse",
			Event:      "before_commit",
			Action:     "notify_only",
			Occurrence: 1,
		}},
	})
	c, br, _ := dialAndAuth(t, addr, false, false)
	defer c.Close()

	// Open a transaction first so before_commit applies to an active tx.
	var buf []byte
	buf, _ = (&pgproto3.Parse{Name: "sb", Query: "BEGIN"}).Encode(buf)
	buf, _ = (&pgproto3.Bind{PreparedStatement: "sb"}).Encode(buf)
	buf, _ = (&pgproto3.Execute{}).Encode(buf)
	// Pipelined: Parse("s1", SELECT) -> Close("s1") -> Parse("s1", COMMIT) -> Bind("s1") -> Execute -> Sync.
	buf, _ = (&pgproto3.Parse{Name: "s1", Query: "SELECT 1"}).Encode(buf)
	buf, _ = (&pgproto3.Close{ObjectType: 'S', Name: "s1"}).Encode(buf)
	buf, _ = (&pgproto3.Parse{Name: "s1", Query: "COMMIT"}).Encode(buf)
	buf, _ = (&pgproto3.Bind{PreparedStatement: "s1"}).Encode(buf)
	buf, _ = (&pgproto3.Execute{}).Encode(buf)
	buf, _ = (&pgproto3.Sync{}).Encode(buf)
	_, _ = c.Write(buf)
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			t.Fatalf("re-parse pipeline failed: %v", err)
		}
		if f.Type == 'Z' {
			break
		}
	}
	if p.Stats().TriggeredFaults != 1 {
		t.Fatalf("expected re-parsed COMMIT after Close to trigger before_commit, got %+v", p.Stats())
	}
}

func TestProxyBeforeCommitSkipsIdleAndRejectsMultiStmtBatch(t *testing.T) {
	fp := startFakePG(t)
	p, addr := startTestProxy(t, fp.ln.Addr().String(), Options{
		Rules: []FaultRule{{
			ID:         "c05-guard",
			Event:      "before_commit",
			Action:     "notify_only",
			Occurrence: 1,
		}},
	})
	c, br, _ := dialAndAuth(t, addr, false, false)
	defer c.Close()

	// Standalone COMMIT outside a tx must NOT trigger before_commit.
	q, _ := (&pgproto3.Query{String: "COMMIT"}).Encode(nil)
	_, _ = c.Write(q)
	for {
		f, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			t.Fatalf("idle commit failed: %v", err)
		}
		if f.Type == 'Z' {
			break
		}
	}
	if p.Stats().TriggeredFaults != 0 {
		t.Fatalf("idle COMMIT must not fire before_commit, got %+v", p.Stats())
	}

	// Multi-statement simple Query batch with BEGIN; INSERT; COMMIT; is rejected while before_commit is armed.
	batchQ, _ := (&pgproto3.Query{String: "BEGIN; INSERT INTO orders VALUES (1); COMMIT;"}).Encode(nil)
	_, _ = c.Write(batchQ)
	if _, err := ReadTypedFrame(br, DefaultMaxMessageBytes); err == nil {
		t.Fatal("expected multi-statement Query batch with COMMIT to be rejected while before_commit is armed")
	}
	if !hasEventType(p.Events(), "unsupported_protocol_mode") {
		t.Fatalf("expected unsupported_protocol_mode event, got %+v", p.Events())
	}
}

func TestProxyTriggerReleaseNilBody(t *testing.T) {
	fp := startFakePG(t)
	p, _ := startTestProxy(t, fp.ln.Addr().String(), Options{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/trigger/release", nil)
	req.Body = nil
	p.ControlHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on nil POST /trigger/release body, got %d", rec.Code)
	}
}

func TestProxySessionStateCap(t *testing.T) {
	fp := startFakePG(t)
	p, addr := startTestProxy(t, fp.ln.Addr().String(), Options{})
	c, br, _ := dialAndAuth(t, addr, false, false)
	defer c.Close()

	// Use distinct statement names so the proxy hits the per-session cap even if upstream responds fast.
	var buf []byte
	for i := 0; i <= maxSessionState; i++ {
		buf, _ = (&pgproto3.Parse{Name: fmt.Sprintf("s%d", i), Query: "SELECT 1"}).Encode(buf)
	}
	_, _ = c.Write(buf)
	for {
		_, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
		if err != nil {
			break
		}
	}
	if !hasEventType(p.Events(), "session_state_limit_reached") {
		t.Fatalf("expected session_state_limit_reached event, got %+v", p.Events())
	}
}

func hasEventType(events []domain.Event, evType string) bool {
	for _, ev := range events {
		if ev.Type == evType {
			return true
		}
	}
	return false
}
