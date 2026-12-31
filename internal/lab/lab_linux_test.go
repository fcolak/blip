package lab

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const topoData = `{"name":"x","nodes":{
 "leaf1":{"longname":"clab-x-leaf1","kind":"nokia_srlinux"},
 "spine1":{"longname":"clab-x-spine1","kind":"nokia_srlinux"},
 "br":{"longname":"br","kind":"bridge"}},
 "links":[
 {"endpoints":{"a":{"node":"leaf1","interface":"e1-49","peer":"z"},"z":{"node":"spine1","interface":"e1-1","peer":"a"}}},
 {"a":{"node":"leaf1","interface":"e1-2"},"z":{"node":"br","interface":"p1"}}]}`

func TestTopology(t *testing.T) {
	l := &Lab{Nodes: map[string]Node{}}
	if err := l.parse([]byte(topoData)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"leaf1:e1-49", "leaf1:ethernet-1/49", "spine1:e1-1"} {
		k, err := l.FindLink(name)
		if err != nil || k.String() != "leaf1:e1-49 - spine1:e1-1" || k.B.Container != "clab-x-spine1" {
			t.Errorf("%s: %v %v", name, k, err)
		}
	}
	for name, want := range map[string]string{
		"leaf1:e1-7": "e1-49, e1-2", "nope:e1-1": "no linked node", "leaf1:e1-2": "two containers"} {
		if _, err := l.FindLink(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if c := l.StopNode(l.Nodes["spine1"]); len(c.Links) != 1 || c.Links[0].Iface != "e1-1" {
		t.Errorf("node links %+v", c.Links)
	}
}

func TestLinuxNames(t *testing.T) {
	for _, c := range []struct{ kind, port, want string }{
		{"nokia_srlinux", "ethernet-1/49", "e1-49"},
		{"nokia_srlinux", "ethernet-1/3/2", "e1-3-2"},
		{"nokia_srlinux", "e1-49", "e1-49"},
		{"arista_ceos", "Ethernet1", "eth1 et1"},
		{"ceos", "Et12", "eth12 et12"},
		{"arista_ceos", "Ethernet5/2/1", "eth5_2_1 et5_2_1"},
		{"arista_ceos", "eth1", "eth1"},
		{"frr", "eth1", "eth1"},
		{"frr", "Ethernet1", "Ethernet1"},
	} {
		if got := strings.Join(linuxNames(c.kind, c.port), " "); got != c.want {
			t.Errorf("%s %s: got %q, want %q", c.kind, c.port, got, c.want)
		}
	}
}

func TestPickAddress(t *testing.T) {
	const addrs = `[{"ifname":"lo","addr_info":[{"local":"127.0.0.1","scope":"host"}]},
	 {"ifname":"eth0","addr_info":[{"local":"172.20.20.7","scope":"global"}]},
	 {"ifname":"eth1","addr_info":[{"local":"192.168.100.1","scope":"global"}]}%s]`
	one := strings.Replace(addrs, "%s", "", 1)
	two := strings.Replace(addrs, "%s", `,{"ifname":"eth2","addr_info":[{"local":"10.0.0.1","scope":"global"}]}`, 1)
	for _, c := range []struct{ data, want, ip, err string }{
		{one, "", "192.168.100.1", ""},
		{two, "", "", "h:eth1, h:eth2"},
		{two, "eth2", "10.0.0.1", ""},
		{one, "eth9", "", "no IPv4 address on eth9"},
		{"[]", "", "", "data interface"},
	} {
		_, ip, err := pickAddress([]byte(c.data), "h", c.want)
		if ip != c.ip || (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("want %q: got %q %v", c.want, ip, err)
		}
	}
}

func TestPickRoute(t *testing.T) {
	const viaEth1 = `[{"dst":"10.4.0.10","gateway":"10.3.0.1","dev":"eth1","prefsrc":"10.3.0.10"}]`
	if i, ip, hop, err := pickRoute([]byte(viaEth1), "h", "10.4.0.10", ""); err != nil || i != "eth1" || ip != "10.3.0.10" || hop != "10.3.0.1" {
		t.Error(i, ip, hop, err)
	}
	if _, _, _, err := pickRoute([]byte(viaEth1), "h", "10.4.0.10", "eth2"); err == nil {
		t.Error("other interface accepted")
	}
	_, _, _, err := pickRoute([]byte(`[{"dev":"eth0","prefsrc":"172.20.20.7"}]`), "h", "10.4.0.10", "")
	if err == nil || !strings.Contains(err.Error(), "ip route add") {
		t.Error(err)
	}
}

func TestStateFileIsNeverReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	c := &Change{Drop: []End{{Node: "a"}, {Node: "b"}}}
	if err := c.save(path); err != nil {
		t.Fatal(err)
	}
	if err := (&Change{}).save(path); !os.IsExist(err) {
		t.Errorf("second save: %v", err)
	}
}

func TestPath(t *testing.T) {
	k := func(a, b string) Link { return Link{End{Node: a}, End{Node: b}} }
	up := []Link{k("leaf2", "spine1"), k("h2", "leaf2"), k("leaf1", "spine1"), k("h1", "leaf1")}
	if got := strings.Join(Path(up, "h1", "h2"), " "); got != "h1 leaf1 spine1 leaf2 h2" {
		t.Errorf("got %q", got)
	}
	if Path(up[1:], "h1", "h2") != nil {
		t.Error("path with a missing link accepted")
	}
	if Path(append(up, k("leaf1", "spine2")), "h1", "h2") != nil {
		t.Error("extra link ignored")
	}
}
