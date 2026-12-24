package main

import (
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"net/netip"
)

const (
	mtu      = 1380
	maxBatch = 10
	maxBody  = 2 + maxBatch*(2+mtu) + 255
)

var errRecord = errors.New("invalid tunnel record")
var errPacket = errors.New("invalid IP packet")
var order = binary.BigEndian

// Parse the exact L3 envelope. The receiving IP stack verifies transport checksums.
func endpoints(b []byte) (src, dst netip.Addr, err error) {
	if len(b) >= 20 && len(b) <= mtu {
		switch b[0] >> 4 {
		case 4:
			// Fixed header only. Source-routing options must not change the ACL destination.
			if b[0] == 0x45 && int(order.Uint16(b[2:])) == len(b) {
				return netip.AddrFrom4([4]byte(b[12:16])), netip.AddrFrom4([4]byte(b[16:20])), nil
			}
		case 6:
			if len(b) >= 40 && int(order.Uint16(b[4:]))+40 == len(b) {
				// Limit this profile to direct upper-layer protocols, no extension chains.
				switch b[6] {
				case 6, 17, 58:
					return netip.AddrFrom16([16]byte(b[8:24])), netip.AddrFrom16([16]byte(b[24:40])), nil
				}
			}
		}
	}
	return src, dst, errPacket
}

type packet struct {
	n    int
	data [mtu + 1]byte
}
type record struct {
	buf        [maxBody + 2]byte
	pos, count int
}

func (r *record) start() { r.pos = 4; r.count = 0 }
func (r *record) add(p *packet) {
	order.PutUint16(r.buf[r.pos:], uint16(p.n))
	r.pos += 2
	r.pos += copy(r.buf[r.pos:], p.data[:p.n])
	r.count++
}

func (r *record) finish(padded bool) []byte {
	pad := 0
	if padded {
		// Padding is encrypted. Only the choice of bucket varies, never key material.
		pad = (-r.pos) & 63
		if r.pos < 512 {
			pad += 64 * rand.IntN(3)
		}
	}
	end := r.pos + pad
	clear(r.buf[r.pos:end])
	order.PutUint16(r.buf[:], uint16(end-2))
	r.buf[2], r.buf[3] = byte(r.count), byte(pad)
	return r.buf[:end]
}

// A record is validated as a whole before any packet is delivered.
func readRecord(in io.Reader, buf []byte, out *[maxBatch][]byte) (int, error) {
	if _, e := io.ReadFull(in, buf[:2]); e != nil {
		return 0, e
	}
	n := int(order.Uint16(buf))
	if n < 2 || n > maxBody {
		return 0, errRecord
	}
	b := buf[:n]
	if _, e := io.ReadFull(in, b); e != nil {
		return 0, e
	}
	count, pad := int(b[0]), int(b[1])
	if count > maxBatch || pad > len(b)-2 {
		return 0, errRecord
	}
	b = b[2 : len(b)-pad]
	for i := range count {
		if len(b) < 2 {
			return 0, errRecord
		}
		size := int(order.Uint16(b))
		b = b[2:]
		if size < 20 || size > mtu || size > len(b) {
			return 0, errRecord
		}
		out[i] = b[:size]
		b = b[size:]
	}
	if len(b) != 0 {
		return 0, errRecord
	}
	return count, nil
}
