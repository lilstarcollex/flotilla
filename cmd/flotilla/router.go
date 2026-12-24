package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

const queueDepth = 256

var packets = sync.Pool{New: func() any { return new(packet) }}

type slot struct {
	policy peer
	mu     sync.Mutex
	active chan *packet
}

func (s *slot) attach() chan *packet {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		return nil
	}
	s.active = make(chan *packet, queueDepth)
	return s.active
}
func (s *slot) detach() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.active)
	for p := range s.active {
		packets.Put(p)
	}
	s.active = nil
}
func (s *slot) offer(p *packet) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		return false
	}
	// Give a runnable writer one chance to drain a burst. Never wait for
	// network I/O on the TUN reader shared by all clients.
	if len(s.active) == cap(s.active) {
		runtime.Gosched()
	}
	select {
	case s.active <- p:
		return true
	default:
		return false
	}
}

type router struct {
	tun                                      io.ReadWriter
	server                                   bool
	cfg                                      config
	routes                                   map[netip.Addr]*slot
	pins                                     map[string]*slot
	sent, received, denied, dropped, records atomic.Uint64
}

func newRouter(c config, server bool, tun io.ReadWriter) *router {
	r := &router{tun: tun, server: server, cfg: c, routes: make(map[netip.Addr]*slot), pins: make(map[string]*slot)}
	for _, p := range c.Peers {
		s := &slot{policy: p}
		for _, addr := range p.IPs {
			r.routes[addr] = s
		}
		r.pins[p.Pin] = s
	}
	return r
}
func (r *router) report() {
	log.Printf("tx_packets=%d rx_packets=%d denied=%d queue_or_offline_drops=%d tx_records=%d", r.sent.Load(), r.received.Load(), r.denied.Load(), r.dropped.Load(), r.records.Load())
}

// One reader owns TUN even between reconnects. Never replay queued traffic
// from an earlier TLS connection into its replacement.
func (r *router) route() error {
	for {
		p := packets.Get().(*packet)
		n, e := r.tun.Read(p.data[:])
		if e != nil {
			packets.Put(p)
			return e
		}
		p.n = n
		a, b, e := endpoints(p.data[:n])
		if r.server {
			a, b = b, a
		}
		s := r.routes[a]
		if e != nil || s == nil || !s.policy.allows(a, b) {
			r.denied.Add(1)
		} else if s.offer(p) {
			continue
		} else {
			r.dropped.Add(1)
		}
		packets.Put(p)
	}
}
func (r *router) receive(s *slot, frames *[maxBatch][]byte, count int) error {
	for _, b := range frames[:count] {
		a, d, e := endpoints(b)
		if !r.server {
			a, d = d, a
		}
		if e != nil || !s.policy.allows(a, d) {
			r.denied.Add(1)
			return errPacket
		}
	}
	for _, b := range frames[:count] {
		n, e := r.tun.Write(b)
		if e != nil {
			return fmt.Errorf("TUN write: %w", e)
		}
		if n != len(b) {
			return io.ErrShortWrite
		}
	}
	r.received.Add(uint64(count))
	return nil
}

const (
	heartbeat = 10 * time.Second
	silence   = 35 * time.Second
	maxAge    = 6 * time.Hour
	// Conservative application-level rotation threshold, not a TLS record count.
	maxGroups = 1 << 22
)

type writeFunc func([]byte) error

func (r *router) send(ctx context.Context, q <-chan *packet, write writeFunc) error {
	var rec record
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	busy := false
	for group := 0; group < maxGroups; {
		rec.start()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if busy {
				busy = false
				continue
			}
		case p := <-q:
			rec.add(p)
			packets.Put(p)
			busy = true
		drain:
			for rec.count < r.cfg.Batch {
				select {
				case p = <-q:
					rec.add(p)
					packets.Put(p)
				default:
					break drain
				}
			}
		}
		if e := write(rec.finish(r.cfg.Padding == "balanced")); e != nil {
			return e
		}
		r.sent.Add(uint64(rec.count))
		r.records.Add(1)
		group++
	}
	return errors.New("session send limit")
}

// The caller owns the writer (in particular http.ResponseWriter). Join the
// receiver before releasing the peer slot or returning from ServeHTTP.
func (r *router) stream(parent context.Context, s *slot, q chan *packet, in io.ReadCloser, write writeFunc, interrupt func()) error {
	ctx, cancel := context.WithTimeout(parent, maxAge)
	defer cancel()
	var lastRead, lastWrite atomic.Int64
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		var frames [maxBatch][]byte
		var buf [maxBody]byte
		for group := 0; group < maxGroups; group++ {
			n, e := readRecord(in, buf[:], &frames)
			if e == nil {
				e = r.receive(s, &frames, n)
			}
			if e != nil {
				done <- e
				cancel()
				return
			}
			lastRead.Store(int64(time.Since(start)))
		}
		done <- errors.New("session receive limit")
		cancel()
	}()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		check := time.NewTicker(time.Second)
		defer check.Stop()
		for {
			select {
			case <-check.C:
				if time.Since(start)-time.Duration(min(lastRead.Load(), lastWrite.Load())) > silence {
					cancel()
				}
			case <-ctx.Done():
				if interrupt != nil {
					interrupt()
				}
				in.Close()
				return
			}
		}
	}()
	e := r.send(ctx, q, func(b []byte) error {
		if err := write(b); err != nil {
			return err
		}
		lastWrite.Store(int64(time.Since(start)))
		return nil
	})
	cancel()
	<-ended
	readErr := <-done
	if errors.Is(e, context.Canceled) {
		return readErr
	}
	return e
}
