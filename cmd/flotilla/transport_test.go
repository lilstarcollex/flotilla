package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func fixture(t *testing.T) (config, *tls.Config, config, *tls.Config) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "keys")
	args := []string{"-host", "127.0.0.1", "-dir", dir}
	if e := provision(args); e != nil {
		t.Fatal(e)
	}
	if e := provision(args); e == nil {
		t.Fatal("overwrote keys")
	}
	sc, st, e := load(filepath.Join(dir, "server", "config.json"), true)
	if e != nil {
		t.Fatal(e)
	}
	cc, ct, e := load(filepath.Join(dir, "client-1", "config.json"), false)
	if e != nil {
		t.Fatal(e)
	}
	return sc, st, cc, ct
}
func TestConfig(t *testing.T) {
	sc, _, cc, _ := fixture(t)
	for _, origin := range []string{"http://test", "https://u@host", "https://host/path", "https://a?b", "https://example.org:0", "https://example.org:65536", "https://host:", ""} {
		cc.Endpoint = origin
		if cc.validate(false) == nil {
			t.Fatal(origin)
		}
	}
	sc.Peers = append(sc.Peers, sc.Peers[0])
	if sc.validate(true) == nil {
		t.Fatal("duplicate pin")
	}
	sc.Peers[1].Pin = strings.Repeat("a", 64)
	if sc.validate(true) == nil {
		t.Fatal("duplicate IP")
	}
	file := filepath.Join(t.TempDir(), "bad.json")
	for _, body := range []string{`{"unknown":1}`, `{}{}`} {
		if e := os.WriteFile(file, []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
		if _, _, e := load(file, false); e == nil {
			t.Fatal(body)
		}
	}
}
func TestHTTPS(t *testing.T) {
	sc, st, _, ct := fixture(t)
	r := newRouter(sc, true, &bytes.Buffer{})
	srv := httptest.NewUnstartedServer(r)
	srv.TLS = st
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	request := func(tc *tls.Config, method, endpoint string, want int) {
		t.Helper()
		tr := transport(tc, "system")
		defer tr.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, method, srv.URL+endpoint, nil)
		req.Header.Set("Content-Type", media)
		resp, e := tr.RoundTrip(req)
		if want == 0 {
			if e == nil {
				resp.Body.Close()
				t.Fatal("TLS verification expected")
			}
			return
		}
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		if resp.ProtoMajor != 2 || resp.TLS.Version != tls.VersionTLS13 || resp.StatusCode != want {
			t.Fatalf("%v %v", resp.Proto, resp.Status)
		}
		io.Copy(io.Discard, resp.Body)
	}
	public := ct.Clone()
	public.Certificates = nil
	request(public, "GET", "/", 200)
	request(public, "POST", path, 404)
	request(ct, "POST", "/other", 404)
	bad := ct.Clone()
	bad.ServerName = "wrong.invalid"
	request(bad, "GET", "/", 0)
	s := r.pins[sc.Peers[0].Pin]
	s.attach()
	request(ct, "POST", path, 409)
	s.detach()
	delete(r.pins, sc.Peers[0].Pin)
	request(ct, "POST", path, 404)
}

type testTun struct{ ch chan []byte }

func (d testTun) Write(b []byte) (int, error) { d.ch <- bytes.Clone(b); return len(b), nil }
func (d testTun) Read([]byte) (int, error)    { return 0, io.EOF }

// Observe only the test's own loopback connection, below the TLS layer.
type observedListener struct {
	net.Listener
	mu       sync.Mutex
	received bytes.Buffer
}
type observedConn struct {
	net.Conn
	listener *observedListener
}

func (l *observedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &observedConn{c, l}, nil
}

func (c *observedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.listener.mu.Lock()
	c.listener.received.Write(p[:n])
	c.listener.mu.Unlock()
	return n, err
}

func TestDuplexAndCancellation(t *testing.T) {
	sc, st, cc, ct := fixture(t)
	sink1, sink2 := testTun{make(chan []byte, 2)}, testTun{make(chan []byte, 2)}
	sr := newRouter(sc, true, sink1)
	srv := httptest.NewUnstartedServer(sr)
	observer := &observedListener{Listener: srv.Listener}
	srv.Listener = observer
	marker := []byte("lab-fixture-payload-d7f9301e")
	srv.TLS = st
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	cc.Endpoint = srv.URL
	cr := newRouter(cc, false, sink2)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- cr.connect(ctx, ct) }()
	for _, up := range []bool{true, false} {
		slot, sink, b := cr.pins[""], sink1, ipv4(2, 1, 100)
		if !up {
			slot, sink, b = sr.pins[sc.Peers[0].Pin], sink2, ipv4(1, 2, 1320)
		}
		copy(b[32:], marker)
		p := packet{n: len(b)}
		copy(p.data[:], b)
		for !slot.offer(&p) {
			select {
			case e := <-done:
				t.Fatalf("closed: %v", e)
			case <-ctx.Done():
				t.Fatal("session timeout")
			case <-time.After(time.Millisecond):
			}
		}
		select {
		case got := <-sink.ch:
			if !bytes.Equal(got, b) {
				t.Fatal("corrupt payload")
			}
		case <-ctx.Done():
			t.Fatal("data timeout")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("client failed to stop")
	}
	observer.mu.Lock()
	defer observer.mu.Unlock()
	wire := observer.received.Bytes()
	if len(wire) < 5 || wire[0] != 22 || bytes.Contains(wire, marker) || bytes.Contains(wire, []byte(path)) {
		t.Fatal("expected a TLS handshake and no plaintext application marker or path")
	}
	t.Logf("%d bytes observed below TLS, no plaintext marker or path", len(wire))
}
