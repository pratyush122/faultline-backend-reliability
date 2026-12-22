package postgres

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
)

type trickleReader struct {
	data []byte
	pos  int
	step int
}

func (r *trickleReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := r.step
	if n > len(p) {
		n = len(p)
	}
	if r.pos+n > len(r.data) {
		n = len(r.data) - r.pos
	}
	copy(p, r.data[r.pos:r.pos+n])
	r.pos += n
	return n, nil
}

func TestReadStartupFrameHandlesFragmentedAndOversized(t *testing.T) {
	sm := &pgproto3.StartupMessage{
		ProtocolVersion: pgproto3.ProtocolVersion32,
		Parameters:      map[string]string{"user": "app", "database": "checkout_db"},
	}
	encoded, err := sm.Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	// Feed 1 byte per Read call to verify fragment reassembly.
	br := bufio.NewReader(&trickleReader{data: encoded, step: 1})
	frame, err := ReadStartupFrame(br, DefaultMaxStartupBytes)
	if err != nil {
		t.Fatalf("fragmented startup read failed: %v", err)
	}
	if !bytes.Equal(frame.Raw, encoded) {
		t.Fatal("startup raw bytes altered")
	}
	if frame.Code != pgproto3.ProtocolVersion32 {
		t.Fatalf("expected ProtocolVersion32 (%d), got %d", pgproto3.ProtocolVersion32, frame.Code)
	}

	// Oversized startup frame must fail explicitly without allocating huge buffer.
	var huge [8]byte
	binary.BigEndian.PutUint32(huge[:4], uint32(DefaultMaxStartupBytes+100))
	binary.BigEndian.PutUint32(huge[4:8], pgproto3.ProtocolVersion30)
	if _, err := ReadStartupFrame(bufio.NewReader(bytes.NewReader(huge[:])), DefaultMaxStartupBytes); err == nil {
		t.Fatal("expected oversized startup packet error")
	}

	// Too-short startup frame (< 8 bytes).
	var short [4]byte
	binary.BigEndian.PutUint32(short[:4], 4)
	if _, err := ReadStartupFrame(bufio.NewReader(bytes.NewReader(short[:])), DefaultMaxStartupBytes); err == nil {
		t.Fatal("expected too-short startup packet error")
	}
}

func TestReadTypedFrameHandlesCombinedAndOversized(t *testing.T) {
	q1, err := (&pgproto3.Query{String: "BEGIN"}).Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	q2, err := (&pgproto3.Query{String: "COMMIT"}).Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	combined := append(append([]byte{}, q1...), q2...)
	br := bufio.NewReader(&trickleReader{data: combined, step: 2})

	f1, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
	if err != nil || f1.Type != 'Q' || !bytes.Equal(f1.Raw, q1) {
		t.Fatalf("frame 1 mismatch: err=%v type=%q", err, f1.Type)
	}
	f2, err := ReadTypedFrame(br, DefaultMaxMessageBytes)
	if err != nil || f2.Type != 'Q' || !bytes.Equal(f2.Raw, q2) {
		t.Fatalf("frame 2 mismatch: err=%v type=%q", err, f2.Type)
	}

	// Oversized typed frame rejected.
	var hdr [5]byte
	hdr[0] = 'Q'
	binary.BigEndian.PutUint32(hdr[1:5], uint32(DefaultMaxMessageBytes+5))
	if _, err := ReadTypedFrame(bufio.NewReader(bytes.NewReader(hdr[:])), DefaultMaxMessageBytes); err == nil {
		t.Fatal("expected oversized message error")
	}
	// Invalid length (< 4) rejected.
	hdr[0] = 'Q'
	binary.BigEndian.PutUint32(hdr[1:5], 3)
	if _, err := ReadTypedFrame(bufio.NewReader(bytes.NewReader(hdr[:])), DefaultMaxMessageBytes); err == nil {
		t.Fatal("expected invalid message length error")
	}
}
