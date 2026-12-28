// Package probe defines the probe packet and the helper processes that send,
// receive and capture it inside the network namespaces of lab containers.
package probe

import (
	"bytes"
	"encoding/binary"
	"io"
)

// PayloadSize is the UDP payload of every probe.
const PayloadSize = 64

// magic marks a probe. Captures search for it in the whole frame, so it is
// found behind any encapsulation, such as VXLAN or MPLS.
var magic = []byte("\xb1\x1bBLIP\x00\x01")

const headerSize = 28

// Probe is the content of one probe packet.
type Probe struct {
	Run    uint32 // random, one per test attempt
	Flow   uint16
	Seq    uint32
	SentAt int64 // CLOCK_MONOTONIC, nanoseconds
}

// Encode writes p into buf, which must hold at least PayloadSize bytes.
func (p Probe) Encode(buf []byte) {
	copy(buf, magic)
	binary.BigEndian.PutUint32(buf[8:], p.Run)
	binary.BigEndian.PutUint16(buf[12:], p.Flow)
	binary.BigEndian.PutUint32(buf[16:], p.Seq)
	binary.BigEndian.PutUint64(buf[20:], uint64(p.SentAt))
}

// Find looks for a probe anywhere in a frame.
func Find(frame []byte) (Probe, bool) {
	i := bytes.Index(frame, magic)
	if i < 0 || len(frame) < i+headerSize {
		return Probe{}, false
	}
	b := frame[i:]
	return Probe{
		Run:    binary.BigEndian.Uint32(b[8:]),
		Flow:   binary.BigEndian.Uint16(b[12:]),
		Seq:    binary.BigEndian.Uint32(b[16:]),
		SentAt: int64(binary.BigEndian.Uint64(b[20:])),
	}, true
}

// Kind says what a Record reports.
type Kind uint16

const (
	Ready Kind = iota + 1 // the helper is set up; for the sender, Time is when probe 0 is due
	Seen                  // a probe was received or captured
	Late                  // the sender fell behind; Time is the largest delay so far, in ns
)

// Record is what helper processes write to stdout for the main process.
type Record struct {
	Kind  Kind
	Iface uint16 // capture only: index into the list of captured interfaces
	Run   uint32
	Flow  uint16
	_     uint16
	Seq   uint32
	Time  int64
}

const recordSize = 24

// WriteRecord writes r in one Write call.
func WriteRecord(w io.Writer, r Record) error {
	var b [recordSize]byte
	binary.BigEndian.PutUint16(b[0:], uint16(r.Kind))
	binary.BigEndian.PutUint16(b[2:], r.Iface)
	binary.BigEndian.PutUint32(b[4:], r.Run)
	binary.BigEndian.PutUint16(b[8:], r.Flow)
	binary.BigEndian.PutUint32(b[12:], r.Seq)
	binary.BigEndian.PutUint64(b[16:], uint64(r.Time))
	_, err := w.Write(b[:])
	return err
}

// ReadRecord reads one record.
func ReadRecord(r io.Reader) (Record, error) {
	var b [recordSize]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return Record{}, err
	}
	return Record{
		Kind:  Kind(binary.BigEndian.Uint16(b[0:])),
		Iface: binary.BigEndian.Uint16(b[2:]),
		Run:   binary.BigEndian.Uint32(b[4:]),
		Flow:  binary.BigEndian.Uint16(b[8:]),
		Seq:   binary.BigEndian.Uint32(b[12:]),
		Time:  int64(binary.BigEndian.Uint64(b[16:])),
	}, nil
}
