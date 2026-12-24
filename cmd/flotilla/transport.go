package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"syscall"
	"time"
)

const media = "application/octet-stream"

// Only this listener/dialer's TCP sockets are affected. A requested algorithm
// must be available to the process. Do not silently substitute another one.
func socketControl(cc string) func(string, string, syscall.RawConn) error {
	if cc != "bbr" {
		return nil
	}
	return func(_, _ string, conn syscall.RawConn) error {
		var optErr error
		err := conn.Control(func(fd uintptr) {
			optErr = syscall.SetsockoptString(int(fd), syscall.IPPROTO_TCP, syscall.TCP_CONGESTION, cc)
		})
		if err != nil {
			return err
		}
		if optErr != nil {
			return fmt.Errorf("TCP_CONGESTION=%s: %w", cc, optErr)
		}
		return nil
	}
}

func (r *router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if req.Method == http.MethodGet && req.URL.Path == "/" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, "Online\n")
		return
	}
	if req.Method != http.MethodPost || req.URL.Path != path || req.URL.RawQuery != "" || req.ProtoMajor != 2 ||
		req.Header.Get("Content-Type") != media || req.Header.Get("Content-Encoding") != "" ||
		req.TLS == nil || req.TLS.Version != tls.VersionTLS13 || len(req.TLS.VerifiedChains) == 0 {
		http.NotFound(w, req)
		return
	}
	s := r.pins[fingerprint(req.TLS.VerifiedChains[0][0].Raw)]
	if s == nil {
		http.NotFound(w, req)
		return
	}
	q := s.attach()
	if q == nil {
		http.Error(w, "Conflict", http.StatusConflict)
		return
	}
	defer s.detach()
	ctrl := http.NewResponseController(w)
	w.Header().Set("Content-Type", media)
	nextRefresh := time.Now()
	if e := ctrl.SetWriteDeadline(nextRefresh.Add(30 * time.Second)); e != nil {
		return
	}
	w.WriteHeader(http.StatusOK)
	if e := ctrl.Flush(); e != nil {
		return
	}
	log.Print("authenticated HTTP/2 session opened")
	write := func(b []byte) error {
		// The heartbeat ensures there is a write at least every 20 seconds.
		// Avoid two HTTP/2 control operations per group under heavy load.
		if now := time.Now(); !now.Before(nextRefresh) {
			if e := ctrl.SetWriteDeadline(now.Add(30 * time.Second)); e != nil {
				return e
			}
			nextRefresh = now.Add(4 * time.Second)
		}
		if _, e := w.Write(b); e != nil {
			return e
		}
		return ctrl.Flush()
	}
	ctx, cancel := context.WithDeadline(req.Context(), req.TLS.VerifiedChains[0][0].NotAfter)
	defer cancel()
	e := r.stream(ctx, s, q, req.Body, write, nil)
	log.Printf("session closed: %v", e)
}

func (r *router) serve(ctx context.Context, tc *tls.Config) error {
	srv := &http.Server{Addr: r.cfg.Listen, TLSConfig: tc, Handler: r, ReadHeaderTimeout: 8 * time.Second,
		HTTP2:       &http.HTTP2Config{MaxConcurrentStreams: 8},
		IdleTimeout: 45 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	lc := net.ListenConfig{Control: socketControl(r.cfg.Congestion)}
	ln, e := lc.Listen(ctx, "tcp", srv.Addr)
	if e != nil {
		return e
	}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	log.Printf("listening on %s, congestion=%s", ln.Addr(), r.cfg.Congestion)
	e = srv.ServeTLS(ln, "", "")
	if errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}

func transport(tc *tls.Config, congestion string) *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP2(true)
	return &http.Transport{TLSClientConfig: tc, Protocols: protocols, DisableCompression: true,
		DialContext:         (&net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second, Control: socketControl(congestion)}).DialContext,
		TLSHandshakeTimeout: 8 * time.Second, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 16 << 10}
}

func (r *router) connect(parent context.Context, tc *tls.Config) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	tr := transport(tc, r.cfg.Congestion)
	defer tr.CloseIdleConnections()
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, r.cfg.Endpoint+path, pr)
	if e != nil {
		return e
	}
	req.Header.Set("Content-Type", media)
	// ResponseHeaderTimeout alone does not bound a streaming request body.
	opening := time.AfterFunc(15*time.Second, cancel)
	resp, e := tr.RoundTrip(req)
	opening.Stop()
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 || resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 ||
		resp.Header.Get("Content-Type") != media || resp.Header.Get("Content-Encoding") != "" {
		return fmt.Errorf("unexpected response %s %s", resp.Proto, resp.Status)
	}
	s := r.pins[""]
	q := s.attach()
	if q == nil {
		return errors.New("session already open")
	}
	defer s.detach()
	log.Printf("connected %s TLS 1.3 %s congestion=%s", resp.Proto, tls.CipherSuiteName(resp.TLS.CipherSuite), r.cfg.Congestion)
	write := func(b []byte) error { _, e := pw.Write(b); return e }
	session, end := context.WithDeadline(ctx, resp.TLS.VerifiedChains[0][0].NotAfter)
	defer end()
	return r.stream(session, s, q, resp.Body, write, func() { cancel(); pw.CloseWithError(context.Canceled) })
}
func (r *router) dial(ctx context.Context, tc *tls.Config) error {
	backoff := 250 * time.Millisecond
	for ctx.Err() == nil {
		start := time.Now()
		e := r.connect(ctx, tc)
		if ctx.Err() != nil {
			break
		}
		if time.Since(start) > time.Minute {
			backoff = 250 * time.Millisecond
		}
		wait := backoff + rand.N(backoff/2)
		log.Printf("disconnected: %v, retry in %v", e, wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		backoff = min(10*time.Second, 2*backoff)
	}
	return nil
}
