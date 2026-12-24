package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"net/netip"
	"testing"
	"testing/iotest"
)

func ipv4(src, dst byte, n int) []byte {
	p := make([]byte, n)
	p[0] = 0x45
	p[8] = 64
	p[9] = 17
	order.PutUint16(p[2:], uint16(n))
	copy(p[12:], []byte{10, 73, 0, src, 10, 73, 0, dst})
	return p
}
func ipv6() []byte {
	p := make([]byte, 48)
	p[0] = 0x60
	p[6] = 17
	p[7] = 64
	p[5] = 8
	copy(p[8:], netip.MustParseAddr("fd73::2").AsSlice())
	copy(p[24:], netip.MustParseAddr("fd73::1").AsSlice())
	return p
}
func TestFraming(t *testing.T) {
	for _, padded := range []bool{false, true} {
		var seq bytes.Buffer
		for i := 0; i <= maxBatch; i++ {
			var r record
			r.start()
			for j := range i {
				p := packet{n: mtu - j}
				copy(p.data[:], ipv4(2, 1, p.n))
				r.add(&p)
			}
			wire := r.finish(padded)
			if padded && len(wire)%64 != 0 {
				t.Fatal("alignment")
			}
			seq.Write(wire)
		}
		in := iotest.OneByteReader(&seq)
		var buf [maxBody]byte
		var frames [maxBatch][]byte
		for i := 0; i <= maxBatch; i++ {
			n, e := readRecord(in, buf[:], &frames)
			if e != nil || n != i {
				t.Fatalf("count=%d error=%v", n, e)
			}
			for j := range n {
				if !bytes.Equal(frames[j], ipv4(2, 1, mtu-j)) {
					t.Fatal("payload")
				}
			}
		}
		if _, e := readRecord(in, buf[:], &frames); e != io.EOF {
			t.Fatal(e)
		}
	}
}
func TestSpecificationVectors(t *testing.T) {
	for _, v := range []struct {
		wire string
		want int
	}{
		{"00020000", 0},
		{"00050003000000", 0},
		{"001801000014450000140000000040fd00000a4900020a490001", 1},
		{"00030000ff", -1},
	} {
		b, e := hex.DecodeString(v.wire)
		if e != nil {
			t.Fatal(e)
		}
		var buf [maxBody]byte
		var frames [maxBatch][]byte
		got, e := readRecord(bytes.NewReader(b), buf[:], &frames)
		if v.want < 0 && e == nil || v.want >= 0 && (e != nil || v.want != got) {
			t.Fatalf("%s: count %d err %v", v.wire, got, e)
		}
		if v.want == 1 {
			a, d, e := endpoints(frames[0])
			if e != nil || a.String() != "10.73.0.2" || d.String() != "10.73.0.1" {
				t.Fatal("vector addresses")
			}
		}
	}
}

func TestRecordBounds(t *testing.T) {
	for _, b := range [][]byte{{}, {0}, {0, 1, 0}, {255, 255}, {0, 2, 11, 0}, {0, 2, 0, 1}, {0, 3, 0, 0, 1}, {0, 2, 1, 0}, {0, 4, 1, 0, 0, 19}, {0, 4, 1, 0, 0, 21}, {0, 4, 1, 0, 0}} {
		var buf [maxBody]byte
		var frames [maxBatch][]byte
		if _, e := readRecord(bytes.NewReader(b), buf[:], &frames); e == nil {
			t.Fatalf("accepted %x", b)
		}
	}
}
func TestIPPolicy(t *testing.T) {
	p := peer{IPs: []netip.Addr{netip.MustParseAddr("10.73.0.2"), netip.MustParseAddr("fd73::2")}, Networks: []netip.Prefix{netip.MustParsePrefix("10.73.0.1/32"), netip.MustParsePrefix("fd73::1/128")}}
	s := &slot{policy: p}
	var tun bytes.Buffer
	r := router{server: true, tun: &tun}
	frames := [maxBatch][]byte{ipv4(2, 1, 64), ipv6()}
	if e := r.receive(s, &frames, 2); e != nil || tun.Len() != 112 {
		t.Fatal(e)
	}
	tun.Reset()
	opt := ipv4(2, 1, 64)
	opt[0] = 0x46
	ext := ipv6()
	ext[6] = 43
	for _, bad := range [][]byte{ipv4(3, 1, 64), ipv4(2, 3, 64), ipv4(2, 1, 64)[:60], opt, ext, ipv6()[:40], nil} {
		frames[1] = bad
		if e := r.receive(s, &frames, 2); !errors.Is(e, errPacket) || tun.Len() != 0 {
			t.Fatalf("policy failed for %x", bad)
		}
	}
	r.server = false
	if e := r.receive(s, &frames, 1); e == nil {
		t.Fatal("wrong direction")
	}
	frames[0] = ipv4(1, 2, 64)
	if e := r.receive(s, &frames, 1); e != nil {
		t.Fatal(e)
	}
}

func TestQueueLifeCycle(t *testing.T) {
	var s slot
	if s.offer(new(packet)) || s.attach() == nil || s.attach() != nil {
		t.Fatal("slot state")
	}
	for range queueDepth {
		if !s.offer(new(packet)) {
			t.Fatal("early drop")
		}
	}
	if s.offer(new(packet)) {
		t.Fatal("queue overrun")
	}
	s.detach()
	if len(s.attach()) != 0 {
		t.Fatal("replayed packet")
	}
	s.detach()
}

func BenchmarkEncode(b *testing.B) {
	p := packet{n: mtu}
	var rec record
	b.ReportAllocs()
	b.SetBytes(maxBatch * mtu)
	for b.Loop() {
		rec.start()
		for range maxBatch {
			rec.add(&p)
		}
		rec.finish(true)
	}
}
func BenchmarkDecode(b *testing.B) {
	p := packet{n: mtu}
	var rec record
	rec.start()
	for range maxBatch {
		rec.add(&p)
	}
	wire := rec.finish(true)
	var in bytes.Reader
	var buf [maxBody]byte
	var out [maxBatch][]byte
	b.ReportAllocs()
	b.SetBytes(maxBatch * mtu)
	for b.Loop() {
		in.Reset(wire)
		if _, e := readRecord(&in, buf[:], &out); e != nil {
			b.Fatal(e)
		}
	}
}
