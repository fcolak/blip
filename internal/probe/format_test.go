package probe

import (
	"bytes"
	"testing"
)

func TestFindBehindEncapsulation(t *testing.T) {
	want := Probe{Run: 0xdeadbeef, Flow: 15, Seq: 70000, SentAt: 1234567890123}
	payload := make([]byte, PayloadSize)
	want.Encode(payload)
	for _, outer := range []int{0, 42, 92, 131} { // bare, UDP, VXLAN, odd offset
		frame := append(bytes.Repeat([]byte{0xb1}, outer), payload...)
		got, ok := Find(frame)
		if !ok || got != want {
			t.Errorf("outer %d: got %+v, %v", outer, got, ok)
		}
	}
}

func TestFindRejects(t *testing.T) {
	payload := make([]byte, PayloadSize)
	Probe{}.Encode(payload)
	if _, ok := Find(payload[:headerSize-1]); ok {
		t.Error("truncated probe accepted")
	}
	if _, ok := Find(make([]byte, 200)); ok {
		t.Error("unmarked frame accepted")
	}
}

func TestRecordRoundTrip(t *testing.T) {
	want := Record{Kind: Seen, Iface: 3, Run: 9, Flow: 7, Seq: 123456, Time: -5}
	var b bytes.Buffer
	if err := WriteRecord(&b, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRecord(&b)
	if err != nil || got != want {
		t.Fatalf("got %+v, %v", got, err)
	}
}
