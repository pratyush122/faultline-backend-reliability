package main

import (
	"io"
	"net"
	"testing"
	"time"
)

func TestProxyConnPreservesHalfCloseResponse(t *testing.T) {
	upstreamLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstreamLn.Close()

	go func() {
		conn, err := upstreamLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		req, _ := io.ReadAll(conn)
		time.Sleep(25 * time.Millisecond)
		_, _ = conn.Write(append([]byte("ECHO:"), req...))
	}()

	relayLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer relayLn.Close()

	go func() {
		c, err := relayLn.Accept()
		if err != nil {
			return
		}
		proxyConn(c, upstreamLn.Addr().String())
	}()

	client, err := net.Dial("tcp", relayLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	if _, err := client.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := client.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	resp, err := io.ReadAll(client)
	if err != nil {
		t.Fatal(err)
	}
	if string(resp) != "ECHO:ping" {
		t.Fatalf("expected full half-close response ECHO:ping, got %q", resp)
	}
}
