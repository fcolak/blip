package probe

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Now returns CLOCK_MONOTONIC in nanoseconds. All blip processes run on one
// machine, so this clock is shared between them and never jumps.
func Now() int64 {
	var ts syscall.Timespec
	const clockMonotonic = 1
	if _, _, e := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, clockMonotonic, uintptr(unsafe.Pointer(&ts)), 0); e != 0 {
		panic("clock_gettime: " + e.Error())
	}
	return ts.Nano()
}

// exitWithParent ends this process when the main process closes our stdin,
// which also happens when the main process is killed.
func exitWithParent() {
	go func() {
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
}

// DueAt is when a probe is scheduled: flows are spread evenly over the interval.
func DueAt(start int64, interval time.Duration, flows, flow int, seq int64) int64 {
	return start + seq*int64(interval) + int64(flow)*int64(interval)/int64(flows)
}

// Route is how the probes of one test leave the source host.
type Route struct {
	Iface   string
	NextHop string // gateway, or the destination when it is on the same subnet
	Src     string
	Dst     string
}

// Send sends probes until the parent goes away.
//
// Probes are complete Ethernet frames, sent to the next hop MAC address found
// at the start. With normal sockets the kernel keeps checking the next hop with
// ARP. When an ARP reply takes the failed path, the host stops sending on every
// flow, also on those that still have a working path.
func Send(rt Route, dstPort, basePort, flows int, interval time.Duration, run uint32) error {
	exitWithParent()
	ifc, err := net.InterfaceByName(rt.Iface)
	if err != nil {
		return err
	}
	mac, err := resolve(rt)
	if err != nil {
		return err
	}
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	to := &syscall.SockaddrLinklayer{Protocol: 0x0008, Ifindex: ifc.Index} // ETH_P_IP in network order
	frames := make([][]byte, flows)
	for i := range frames {
		frames[i] = newFrame(ifc.HardwareAddr, mac, net.ParseIP(rt.Src), net.ParseIP(rt.Dst), uint16(basePort+i), uint16(dstPort))
	}
	start := Now() + int64(50*time.Millisecond)
	if err := WriteRecord(os.Stdout, Record{Kind: Ready, Run: run, Time: start}); err != nil {
		return err
	}
	var maxLate, reported, lastReport int64
	for seq := int64(0); ; seq++ {
		for i, frame := range frames {
			due := DueAt(start, interval, flows, i, seq)
			now := Now()
			if due > now {
				time.Sleep(time.Duration(due - now))
				now = Now()
			}
			maxLate = max(maxLate, now-due)
			setProbe(frame, Probe{Run: run, Flow: uint16(i), Seq: uint32(seq), SentAt: now})
			// A failed send is a lost probe. The receiver sees it as a missing
			// sequence number.
			syscall.Sendto(fd, frame, 0, to)
			if maxLate > reported && now-lastReport > int64(time.Second) {
				reported, lastReport = maxLate, now
				WriteRecord(os.Stdout, Record{Kind: Late, Run: run, Time: maxLate})
			}
		}
	}
}

// resolve finds the MAC address of the next hop by making the kernel ask for it.
func resolve(rt Route) (net.HardwareAddr, error) {
	c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP(rt.NextHop), Port: discardPort})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	for range 50 {
		c.Write([]byte{0})
		time.Sleep(100 * time.Millisecond)
		table, err := os.ReadFile("/proc/self/net/arp")
		if err != nil {
			return nil, err
		}
		if mac := findARP(string(table), rt.NextHop, rt.Iface); mac != nil {
			return mac, nil
		}
	}
	return nil, fmt.Errorf("%s does not answer ARP on %s", rt.NextHop, rt.Iface)
}

const discardPort = 9

// Receive reports every probe of one run that arrives. It also sends one small
// packet to the source now and then, so that switches do not forget the MAC
// address of this otherwise silent host during a long run.
func Receive(ip string, port int, src string, run uint32) error {
	exitWithParent()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip), Port: port})
	if err != nil {
		return err
	}
	if rc, err := c.SyscallConn(); err == nil {
		rc.Control(func(fd uintptr) { bigBuffer(int(fd)) })
	}
	if err := WriteRecord(os.Stdout, Record{Kind: Ready, Run: run}); err != nil {
		return err
	}
	go func() {
		for {
			time.Sleep(10 * time.Second)
			c.WriteToUDP([]byte{0}, &net.UDPAddr{IP: net.ParseIP(src), Port: discardPort})
		}
	}()
	buf := make([]byte, 2048)
	for {
		n, _, err := c.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		if p, ok := Find(buf[:n]); ok && p.Run == run {
			if err := WriteRecord(os.Stdout, Record{Kind: Seen, Run: run, Flow: p.Flow, Seq: p.Seq, Time: Now()}); err != nil {
				return err
			}
		}
	}
}

func bigBuffer(fd int) {
	syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUFFORCE, 4<<20)
}

// Capture reports every probe that crosses the named interfaces, in either
// direction, also when the interface goes down or is replaced meanwhile.
func Capture(ifaces []string) error {
	exitWithParent()
	var mu sync.Mutex
	errs := make(chan error)
	fds := make([]int, len(ifaces))
	idx := make([]int, len(ifaces))
	for i, name := range ifaces {
		var err error
		if fds[i], idx[i], err = openCapture(name); err != nil {
			return fmt.Errorf("capture on %s: %w", name, err)
		}
	}
	if err := WriteRecord(os.Stdout, Record{Kind: Ready}); err != nil {
		return err
	}
	for i, name := range ifaces {
		go func() {
			errs <- captureLoop(fds[i], idx[i], name, func(p Probe) error {
				mu.Lock()
				defer mu.Unlock()
				return WriteRecord(os.Stdout, Record{Kind: Seen, Iface: uint16(i), Run: p.Run, Flow: p.Flow, Seq: p.Seq, Time: Now()})
			})
		}()
	}
	return <-errs
}

// Watching a link must cost little CPU time, because the routers of the lab
// share the machine. If it is too busy, they forward probes so late that they
// look lost. So a capture reads packets in batches, and reports each flow at
// most once per captureEvery: the main process only needs to know which links
// a flow uses and when it came back to one.
const (
	captureBatch = 10 * time.Millisecond
	captureEvery = 100 * time.Millisecond
)

// thinner decides which probes a capture reports.
type thinner map[thinKey]int64

type thinKey struct {
	run  uint32
	flow uint16
}

func (t thinner) report(p Probe, now int64) bool {
	k := thinKey{p.Run, p.Flow}
	if last, ok := t[k]; ok && now-last < int64(captureEvery) {
		return false
	}
	t[k] = now
	return true
}

func captureLoop(fd, index int, name string, emit func(Probe) error) error {
	buf := make([]byte, 2048)
	seen := thinner{}
	flags := 0
	for {
		n, _, err := syscall.Recvfrom(fd, buf, flags)
		if flags != 0 && errors.Is(err, syscall.EAGAIN) {
			// The batch is done. Let the next one collect in the socket buffer.
			time.Sleep(captureBatch)
			flags = 0
			continue
		}
		flags = 0
		switch {
		case err == nil:
			flags = syscall.MSG_DONTWAIT
			if p, ok := Find(buf[:n]); ok && seen.report(p, Now()) {
				if err := emit(p); err != nil {
					return err
				}
			}
			continue
		case errors.Is(err, syscall.EINTR), errors.Is(err, syscall.ENETDOWN):
			// The socket resumes by itself when the interface comes back up.
			continue
		case errors.Is(err, syscall.EAGAIN): // receive timeout
			if ifc, err := net.InterfaceByName(name); err == nil && ifc.Index == index {
				continue
			}
		}
		// The interface was removed. Wait for its replacement.
		syscall.Close(fd)
		for {
			if fd, index, err = openCapture(name); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func openCapture(name string) (fd, index int, err error) {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return 0, 0, err
	}
	// Protocol 0 receives nothing, so no frame of another interface slips in before Bind.
	fd, err = syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, 0, err
	}
	bigBuffer(fd)
	tv := syscall.NsecToTimeval(int64(time.Second))
	if err = syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv); err == nil {
		err = syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: 0x0300, Ifindex: ifc.Index}) // ETH_P_ALL, network order on little-endian
	}
	if err != nil {
		syscall.Close(fd)
		return 0, 0, err
	}
	return fd, ifc.Index, nil
}
