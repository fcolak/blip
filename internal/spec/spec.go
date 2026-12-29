// Package spec describes what to test: host pairs and failures.
package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Test is one service, measured between one pair of hosts.
type Test struct {
	Name string `yaml:"name"`
	From string `yaml:"from"` // host or host:interface
	To   string `yaml:"to"`
}

// Failure is one thing to break. Exactly one of Link and Node is set.
type Failure struct {
	Link string `yaml:"link" json:"link,omitempty"` // node:interface
	Node string `yaml:"node" json:"node,omitempty"`
	Mode string `yaml:"mode" json:"mode"`
}

const (
	Silent = "silent" // link: drop all packets, interfaces stay up
	Down   = "down"   // link: take the interface down, both routers notice
	Reboot = "reboot" // node: stop and start it
)

func (f Failure) String() string {
	if f.Link != "" {
		return "link " + f.Link + ", " + f.Mode
	}
	return "node " + f.Node + ", " + f.Mode
}

// Spec is the content of a tests file.
type Spec struct {
	Tests []Test    `yaml:"tests"`
	Fail  []Failure `yaml:"fail"`
}

// Parse reads a tests file. Unknown keys are errors, so typos are not ignored.
func Parse(data []byte) (Spec, error) {
	var s Spec
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if err := d.Decode(&s); err != nil && !errors.Is(err, io.EOF) {
		return s, err
	}
	return s, s.Validate()
}

// Validate checks the spec and fills in defaults. A spec without failures is
// valid, because "blip check" needs none.
func (s *Spec) Validate() error {
	if len(s.Tests) == 0 {
		return errors.New("no tests: give at least one pair of hosts")
	}
	seen := map[string]bool{}
	for i := range s.Tests {
		t := &s.Tests[i]
		if t.From == "" || t.To == "" {
			return fmt.Errorf("test %d needs both from and to", i+1)
		}
		if t.Name == "" {
			t.Name = host(t.From) + "-" + host(t.To)
		}
		if host(t.From) == host(t.To) {
			return fmt.Errorf("test %s: from and to are the same host", t.Name)
		}
		if seen[t.Name] {
			return fmt.Errorf("two tests are named %s", t.Name)
		}
		seen[t.Name] = true
	}
	for i := range s.Fail {
		f := &s.Fail[i]
		if (f.Link == "") == (f.Node == "") {
			return fmt.Errorf("failure %d needs either link or node", i+1)
		}
		modes := []string{Silent, Down} // the first one is the default
		if f.Node != "" {
			modes = []string{Reboot}
		} else if _, intf := Split(f.Link); intf == "" {
			return fmt.Errorf("link %q must look like node:interface", f.Link)
		}
		if f.Mode == "" {
			f.Mode = modes[0]
		}
		if !slices.Contains(modes, f.Mode) {
			return fmt.Errorf("failure %d: mode %q is not supported, use %s", i+1, f.Mode, strings.Join(modes, " or "))
		}
	}
	return nil
}

// Split separates "node:interface". The interface is empty when not given.
func Split(s string) (node, intf string) {
	node, intf, _ = strings.Cut(s, ":")
	return node, intf
}

func host(s string) string { h, _ := Split(s); return h }
