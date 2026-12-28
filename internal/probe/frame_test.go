package probe

import (
	"net"
	"testing"
)

func TestFrameChecksums(t *testing.T) {
	mac := net.HardwareAddr{2, 0, 0, 0, 0, 1}
	f := newFrame(mac, mac, net.ParseIP("10.3.0.10"), net.ParseIP("10.4.0.10"), 40000, 47000)
	for seq := range uint32(1000) {
		want := Probe{Run: 0xffffffff, Flow: 3, Seq: seq, SentAt: 1 << 40}
		setProbe(f, want)
		ip := f[ethLen:]
		// Adding everything up, checksum included, must give all ones.
		if s := sum(0, ip[:ipLen]); s != 0xffff {
			t.Fatalf("IP checksum: %#x", s)
		}
		if s := sum(17+uint32(len(ip)-ipLen), ip[12:ipLen], ip[ipLen:]); s != 0xffff {
			t.Fatalf("UDP checksum of probe %d: %#x", seq, s)
		}
		if got, ok := Find(f); !ok || got != want {
			t.Fatalf("got %+v", got)
		}
	}
}

func TestFindARP(t *testing.T) {
	const table = "IP address       HW type     Flags       HW address            Mask     Device\n" +
		"10.3.0.1         0x1         0x2         1a:0a:03:ff:00:02     *        eth1\n" +
		"10.3.0.9         0x1         0x0         00:00:00:00:00:00     *        eth1\n"
	if m := findARP(table, "10.3.0.1", "eth1"); m.String() != "1a:0a:03:ff:00:02" {
		t.Errorf("got %v", m)
	}
	if findARP(table, "10.3.0.9", "eth1") != nil || findARP(table, "10.3.0.1", "eth2") != nil {
		t.Error("incomplete entry or wrong interface accepted")
	}
}
