package main

import (
	"flag"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

const (
	maxConcurrentConns = 256
	idleTimeout        = 30 * time.Second
)

func main() {
	listenAddr := flag.String("listen", ":18000", "Local TCP listen address")
	targetAddr := flag.String("target", "", "Target host:port inside the isolated sandbox network")
	flag.Parse()

	if *targetAddr == "" {
		log.Fatal("-target is required")
	}

	ln, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		log.Fatalf("listen %s: %v", *listenAddr, err)
	}
	defer ln.Close()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		_ = ln.Close()
	}()

	sem := make(chan struct{}, maxConcurrentConns)
	var wg sync.WaitGroup
	for {
		client, err := ln.Accept()
		if err != nil {
			break
		}
		select {
		case sem <- struct{}{}:
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer func() { <-sem }()
				proxyConn(c, *targetAddr)
			}(client)
		default:
			_ = client.Close()
		}
	}
	wg.Wait()
}

type closeWriter interface {
	CloseWrite() error
}

func proxyConn(client net.Conn, targetAddr string) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(idleTimeout))

	upstream, err := net.DialTimeout("tcp", targetAddr, 3*time.Second)
	if err != nil {
		return
	}
	defer upstream.Close()
	_ = upstream.SetDeadline(time.Now().Add(idleTimeout))

	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(upstream, client)
	go pipe(client, upstream)
	<-done
	<-done
}
