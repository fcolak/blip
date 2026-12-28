package probe

import (
	"encoding/binary"
	"net"
	"strings"
)

const (
	ethLen = 14
	ipLen  = 20
	udpLen = 8
)

// newFrame builds an Ethernet frame with an IPv4 UDP packet that has room for a probe.
func newFrame(srcMAC, dstMAC net.HardwareAddr, src, dst net.IP, srcPort, dstPort uint16) []byte {
	f := make([]byte, ethLen+ipLen+udpLen+PayloadSize)
	copy(f[0:], dstMAC)
	copy(f[6:], srcMAC)
	f[12], f[13] = 0x08, 0x00
	ip := f[ethLen:]
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:], uint16(len(ip)))
	ip[6] = 0x40 // do not fragment
	ip[8] = 64   // TTL
	ip[9] = 17   // UDP
	copy(ip[12:], src.To4())
	copy(ip[16:], dst.To4())
	binary.BigEndian.PutUint16(ip[10:], ^sum(0, ip[:ipLen]))
	udp := ip[ipLen:]
	binary.BigEndian.PutUint16(udp[0:], srcPort)
	binary.BigEndian.PutUint16(udp[2:], dstPort)
	binary.BigEndian.PutUint16(udp[4:], uint16(len(udp)))
	return f
}

// setProbe writes p into a frame and updates the UDP checksum.
func setProbe(frame []byte, p Probe) {
	ip := frame[ethLen:]
	udp := ip[ipLen:]
	p.Encode(udp[udpLen:])
	udp[6], udp[7] = 0, 0
	c := ^sum(17+uint32(len(udp)), ip[12:ipLen], udp) // pseudo header first
	if c == 0 {
		c = 0xffff // 0 would mean "no checksum"
	}
	binary.BigEndian.PutUint16(udp[6:], c)
}

// sum is the Internet checksum before the final inversion. All parts but the
// last must have an even length.
func sum(s uint32, parts ...[]byte) uint16 {
	for _, b := range parts {
		for i := 0; i+1 < len(b); i += 2 {
			s += uint32(b[i])<<8 | uint32(b[i+1])
		}
		if len(b)%2 == 1 {
			s += uint32(b[len(b)-1]) << 8
		}
	}
	for s > 0xffff {
		s = s>>16 + s&0xffff
	}
	return uint16(s)
}

// findARP looks up a complete entry in the text of /proc/net/arp.
func findARP(table, ip, iface string) net.HardwareAddr {
	for line := range strings.Lines(table) {
		f := strings.Fields(line) // address, type, flags, MAC, mask, device
		if len(f) == 6 && f[0] == ip && f[5] == iface && f[2] != "0x0" {
			if mac, err := net.ParseMAC(f[3]); err == nil {
				return mac
			}
		}
	}
	return nil
}
