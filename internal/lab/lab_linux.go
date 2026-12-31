// Package lab finds the nodes, links and addresses of a running containerlab
// topology, and breaks and restores parts of it.
package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/fcolak/blip/internal/spec"
)

// MgmtIface is the containerlab management interface of Linux containers.
const MgmtIface = "eth0"

// Lab is a deployed topology.
type Lab struct {
	Name     string
	TopoFile string
	Nodes    map[string]Node // by the name used in the topology file
	Links    []Link
}

// Node is a container-based node.
type Node struct {
	Name      string
	Container string
	Kind      string
}

// End is one end of a link. Container is empty when it is not a container.
type End struct {
	Node      string `json:"node"`
	Iface     string `json:"iface"`
	Container string `json:"container"`
}

func (e End) String() string { return e.Node + ":" + e.Iface }

// Link connects two ends.
type Link struct{ A, B End }

func (l Link) String() string { return l.A.String() + " - " + l.B.String() }

// Has tells whether the link ends on node.
func (l Link) Has(node string) bool { return l.A.Node == node || l.B.Node == node }

// command runs a program in its own process group, so that Ctrl+C in the
// terminal reaches only blip, which then cleans up in order.
func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, name, args...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return c
}

func output(ctx context.Context, name string, args ...string) ([]byte, error) {
	c := command(ctx, name, args...)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(string(out))
		}
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
	}
	return out, nil
}

// Open reads the deployed lab that belongs to a topology file.
func Open(ctx context.Context, topo string) (*Lab, error) {
	if _, err := os.Stat(topo); err != nil {
		return nil, err
	}
	out, err := output(ctx, "containerlab", "inspect", "-t", topo, "--format", "json")
	if err != nil {
		return nil, err
	}
	var labs map[string][]struct {
		LabName string `json:"lab_name"`
		AbsPath string `json:"absLabPath"`
		Name    string `json:"name"`
	}
	if err := json.Unmarshal(out, &labs); err != nil || len(labs) == 0 {
		return nil, fmt.Errorf("the lab of %s is not running; deploy it with containerlab first", topo)
	}
	if len(labs) > 1 {
		return nil, fmt.Errorf("%s matches several labs", topo)
	}
	l := &Lab{Nodes: map[string]Node{}}
	var labDir string
	for _, containers := range labs {
		for _, c := range containers {
			l.Name, l.TopoFile = c.LabName, c.AbsPath
			if labDir == "" {
				d, err := output(ctx, "docker", "inspect", "-f", `{{index .Config.Labels "clab-node-lab-dir"}}`, c.Name)
				if err != nil {
					return nil, err
				}
				labDir = filepath.Dir(strings.TrimSpace(string(d)))
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(labDir, "topology-data.json"))
	if err != nil {
		return nil, err
	}
	return l, l.parse(data)
}

// parse reads topology-data.json, which containerlab writes on deploy.
func (l *Lab) parse(data []byte) error {
	type end struct{ Node, Interface string }
	var topo struct {
		Nodes map[string]struct{ Longname, Kind string }
		Links []struct {
			Endpoints struct{ A, Z end }
			A, Z      end // older containerlab versions
		}
	}
	if err := json.Unmarshal(data, &topo); err != nil {
		return fmt.Errorf("topology-data.json: %w", err)
	}
	for name, n := range topo.Nodes {
		if n.Kind == "bridge" || n.Kind == "ovs-bridge" || n.Kind == "host" {
			continue // not a container
		}
		l.Nodes[name] = Node{Name: name, Container: n.Longname, Kind: n.Kind}
	}
	mk := func(e end) End { return End{e.Node, e.Interface, l.Nodes[e.Node].Container} }
	for _, k := range topo.Links {
		a, z := k.Endpoints.A, k.Endpoints.Z
		if a.Node == "" {
			a, z = k.A, k.Z
		}
		l.Links = append(l.Links, Link{mk(a), mk(z)})
	}
	return nil
}

var (
	srlPort = regexp.MustCompile(`^ethernet-(\d+)/(\d+)(?:/(\d+))?$`)
	eosPort = regexp.MustCompile(`(?i)^(?:ethernet|et)(\d+(?:/\d+)*)$`)
)

// linuxNames returns the names that a router port can have in the topology
// file, when the user gave the name that the router itself uses.
func linuxNames(kind, port string) []string {
	switch {
	case strings.HasSuffix(kind, "srlinux"):
		if m := srlPort.FindStringSubmatch(port); m != nil {
			name := "e" + m[1] + "-" + m[2]
			if m[3] != "" {
				name += "-" + m[3]
			}
			return []string{name}
		}
	case strings.HasSuffix(kind, "ceos"):
		// Ethernet1/1 is eth1_1, or et1_1 when the lab sets INTFTYPE to et.
		if m := eosPort.FindStringSubmatch(port); m != nil {
			n := strings.ReplaceAll(m[1], "/", "_")
			return []string{"eth" + n, "et" + n}
		}
	}
	return []string{port}
}

// FindLink finds a link by either of its ends.
func (l *Lab) FindLink(name string) (Link, error) {
	node, intf := spec.Split(name)
	names := linuxNames(l.Nodes[node].Kind, intf)
	var others []string
	for _, k := range l.Links {
		for _, e := range []End{k.A, k.B} {
			if e.Node == node && slices.Contains(names, e.Iface) {
				if k.A.Container == "" || k.B.Container == "" {
					return k, fmt.Errorf("link %s does not connect two containers", k)
				}
				return k, nil
			}
			if e.Node == node {
				others = append(others, e.Iface)
			}
		}
	}
	if len(others) == 0 {
		return Link{}, fmt.Errorf("no link %s: the lab has no linked node %s", name, node)
	}
	return Link{}, fmt.Errorf("no link %s: %s has %s", name, node, strings.Join(others, ", "))
}

// LinksOf returns the links of a node.
func (l *Lab) LinksOf(node string) []Link {
	var out []Link
	for _, k := range l.Links {
		if k.Has(node) {
			out = append(out, k)
		}
	}
	return out
}

// Path puts the links that a flow used in order, from one node to another. It
// returns nil when they do not form exactly one path.
func Path(used []Link, from, to string) []string {
	path := []string{from}
	used = slices.Clone(used)
	for at := from; at != to; {
		next := slices.IndexFunc(used, func(k Link) bool { return k.Has(at) })
		if next < 0 {
			return nil
		}
		k := used[next]
		used = slices.Delete(used, next, next+1)
		if at = k.A.Node; at == path[len(path)-1] {
			at = k.B.Node
		}
		path = append(path, at)
	}
	if len(used) > 0 {
		return nil
	}
	return path
}

// Connected tells whether the cabling still joins two nodes when the links for
// which broken returns true are gone. Traffic cannot pass through a node for
// which host returns true.
func (l *Lab) Connected(from, to string, broken func(Link) bool, host func(node string) bool) bool {
	seen := map[string]bool{from: true}
	for queue := []string{from}; len(queue) > 0; queue = queue[1:] {
		at := queue[0]
		if at == to {
			return true
		}
		if at != from && host(at) {
			continue
		}
		for _, k := range l.LinksOf(at) {
			next := k.A.Node
			if next == at {
				next = k.B.Node
			}
			if !broken(k) && !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	return false
}

// PID returns the main process of a running container.
func PID(ctx context.Context, container string) (int, error) {
	out, err := output(ctx, "docker", "inspect", "-f", "{{.State.Pid}}", container)
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, err
	}
	if pid == 0 {
		return 0, fmt.Errorf("container %s is not running", container)
	}
	return pid, nil
}

// InNetns builds a command that runs in the network namespace of a process.
// Only the network changes, so programs and files are those of this machine.
func InNetns(ctx context.Context, pid int, name string, args ...string) *exec.Cmd {
	return command(ctx, "nsenter", append([]string{"-t", strconv.Itoa(pid), "-n", "--", name}, args...)...)
}

func netnsOutput(ctx context.Context, pid int, args ...string) ([]byte, error) {
	return output(ctx, "nsenter", append([]string{"-t", strconv.Itoa(pid), "-n", "--"}, args...)...)
}

// Pair is a test with its addresses filled in.
type Pair struct {
	Test             spec.Test
	SrcNode, DstNode string
	SrcPID, DstPID   int
	SrcIP, DstIP     string
	SrcIface         string
	DstIface         string
	NextHop          string // gateway, or DstIP on the same subnet
}

// Resolve finds the addresses of a test and checks that its traffic uses the
// fabric and not the management network.
func (l *Lab) Resolve(ctx context.Context, t spec.Test) (Pair, error) {
	p := Pair{Test: t}
	fail := func(err error) (Pair, error) { return p, fmt.Errorf("test %s: %w", t.Name, err) }
	var fromIface, toIface string
	p.SrcNode, fromIface = spec.Split(t.From)
	p.DstNode, toIface = spec.Split(t.To)
	for _, h := range []struct {
		node string
		pid  *int
	}{{p.SrcNode, &p.SrcPID}, {p.DstNode, &p.DstPID}} {
		n, ok := l.Nodes[h.node]
		if !ok {
			return fail(fmt.Errorf("the lab has no container node %s", h.node))
		}
		var err error
		if *h.pid, err = PID(ctx, n.Container); err != nil {
			return fail(err)
		}
	}
	out, err := netnsOutput(ctx, p.DstPID, "ip", "-j", "-4", "addr", "show")
	if err != nil {
		return fail(err)
	}
	if p.DstIface, p.DstIP, err = pickAddress(out, p.DstNode, toIface); err != nil {
		return fail(err)
	}
	out, err = netnsOutput(ctx, p.SrcPID, "ip", "-j", "-4", "route", "get", p.DstIP)
	if err != nil {
		return fail(fmt.Errorf("%s has no route to %s (%w)", p.SrcNode, p.DstIP, err))
	}
	if p.SrcIface, p.SrcIP, p.NextHop, err = pickRoute(out, p.SrcNode, p.DstIP, fromIface); err != nil {
		return fail(err)
	}
	return p, nil
}

func pickAddress(ipAddr []byte, node, want string) (iface, ip string, err error) {
	var links []struct {
		Ifname   string `json:"ifname"`
		AddrInfo []struct {
			Local string `json:"local"`
			Scope string `json:"scope"`
		} `json:"addr_info"`
	}
	if err := json.Unmarshal(ipAddr, &links); err != nil {
		return "", "", err
	}
	var found []string
	for _, k := range links {
		for _, a := range k.AddrInfo {
			if a.Scope != "global" || (want == "" && k.Ifname == MgmtIface) || (want != "" && k.Ifname != want) {
				continue
			}
			if !slices.Contains(found, k.Ifname) {
				found = append(found, k.Ifname)
			}
			if ip == "" {
				iface, ip = k.Ifname, a.Local
			}
		}
	}
	switch {
	case ip == "" && want != "":
		return "", "", fmt.Errorf("%s has no IPv4 address on %s", node, want)
	case ip == "":
		return "", "", fmt.Errorf("%s has no IPv4 address on a data interface", node)
	case len(found) > 1:
		return "", "", fmt.Errorf("%s has several data interfaces, name one of them: %s:%s",
			node, node, strings.Join(found, ", "+node+":"))
	}
	return iface, ip, nil
}

func pickRoute(route []byte, node, dst, want string) (iface, ip, hop string, err error) {
	var routes []struct {
		Dev     string `json:"dev"`
		Prefsrc string `json:"prefsrc"`
		Gateway string `json:"gateway"`
	}
	if err := json.Unmarshal(route, &routes); err != nil {
		return "", "", "", err
	}
	if len(routes) == 0 || routes[0].Prefsrc == "" {
		return "", "", "", fmt.Errorf("%s has no route to %s", node, dst)
	}
	r := routes[0]
	if r.Dev == MgmtIface && want != MgmtIface {
		return "", "", "", fmt.Errorf("%s reaches %s through the management network (%s), so probes would bypass the fabric; "+
			"add a route in %s, such as: ip route add %s/32 via <gateway> dev <data interface>", node, dst, MgmtIface, node, dst)
	}
	if want != "" && r.Dev != want {
		return "", "", "", fmt.Errorf("%s reaches %s through %s, not %s", node, dst, r.Dev, want)
	}
	hop = r.Gateway
	if hop == "" {
		hop = dst
	}
	return r.Dev, r.Prefsrc, hop, nil
}

// ErrQdisc is returned when an interface already has traffic control set.
var ErrQdisc = errors.New("already has traffic control settings, which blip would overwrite")
