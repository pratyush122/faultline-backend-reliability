package postgres

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
)

const (
	DefaultMaxStartupBytes = 10 << 10 // 10 KiB (matches PG MAX_STARTUP_PACKET_LENGTH)
	DefaultMaxMessageBytes = 16 << 20 // 16 MiB

	SSLRequestCode    uint32 = 80877103
	GSSEncRequestCode uint32 = 80877104
	CancelRequestCode uint32 = 80877102
)

// StartupFrame holds a length-prefixed pre-auth packet (StartupMessage, SSLRequest,
// GSSEncRequest, or CancelRequest) with no leading type byte.
type StartupFrame struct {
	Code uint32
	Raw  []byte
}

// TypedFrame holds a standard PostgreSQL v3 message (1-byte type + 4-byte length + body).
type TypedFrame struct {
	Type byte
	Body []byte
	Raw  []byte
}

// ReadStartupFrame reads one startup/negotiation/cancel frame safely with strict length bounds.
func ReadStartupFrame(r *bufio.Reader, maxBytes int) (StartupFrame, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxStartupBytes
	}
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return StartupFrame{}, err
	}
	msgLen := uint64(binary.BigEndian.Uint32(hdr[:]))
	if msgLen < 8 || msgLen > uint64(maxBytes) {
		return StartupFrame{}, fmt.Errorf("invalid startup packet length: %d (bounds 8..%d)", msgLen, maxBytes)
	}
	raw := make([]byte, int(msgLen))
	copy(raw[:4], hdr[:])
	if _, err := io.ReadFull(r, raw[4:]); err != nil {
		return StartupFrame{}, err
	}
	return StartupFrame{
		Code: binary.BigEndian.Uint32(raw[4:8]),
		Raw:  raw,
	}, nil
}

// ReadTypedFrame reads one standard PostgreSQL message safely with strict length bounds.
// Works seamlessly for fragmented TCP reads and multiple pipelined messages in one read.
func ReadTypedFrame(r *bufio.Reader, maxBytes int) (TypedFrame, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxMessageBytes
	}
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return TypedFrame{}, err
	}
	msgLen := uint64(binary.BigEndian.Uint32(hdr[1:5]))
	if msgLen < 4 || msgLen > uint64(maxBytes) {
		return TypedFrame{}, fmt.Errorf("invalid message length %d for type %q (bounds 4..%d)", msgLen, hdr[0], maxBytes)
	}
	raw := make([]byte, 1+int(msgLen))
	copy(raw[:5], hdr[:])
	if msgLen > 4 {
		if _, err := io.ReadFull(r, raw[5:]); err != nil {
			return TypedFrame{}, err
		}
	}
	return TypedFrame{
		Type: hdr[0],
		Body: raw[5:],
		Raw:  raw,
	}, nil
}

// WriteAll writes the complete byte slice to w, returning an error on short write.
func WriteAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}
