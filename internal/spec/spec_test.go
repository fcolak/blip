package spec

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	s, err := Parse([]byte(`
tests:
  - {name: l2-vrf-100, from: "host1:eth1.100", to: "host2:eth1.100"}
  - {from: host3, to: "host4:eth1"}
fail:
  - {link: "leaf1:e1-49", mode: silent}
  - {node: spine1}
  - {link: "leaf1:e1-49", mode: down}
`))
	if err != nil {
		t.Fatal(err)
	}
	if s.Tests[1].Name != "host3-host4" {
		t.Errorf("default name %q", s.Tests[1].Name)
	}
	if s.Fail[1].Mode != Reboot || s.Fail[2].Mode != Down || s.Fail[0].String() != "link leaf1:e1-49, silent" {
		t.Errorf("failures %+v", s.Fail)
	}
}

func TestParseErrors(t *testing.T) {
	const pair = "tests: [{from: a, to: b}]\n"
	for in, want := range map[string]string{
		"":                                 "no tests",
		"tests: [{from: a}]":               "both from and to",
		"tests: [{from: a, to: 'a:eth1'}]": "same host",
		"tests: [{from: a, to: b}, {from: a, to: b}]": "two tests",
		pair + "fail: [{link: 'x:y', node: x}]":       "either link or node",
		pair + "fail: [{node: x, mode: down}]":        "use reboot",
		pair + "fail: [{link: x}]":                    "node:interface",
		pair + "fail: [{link: 'x:y', mode: flap}]":    "not supported",
		pair + "fial: []":                             "fial",
	} {
		if _, err := Parse([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", in, err, want)
		}
	}
}
