package lab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"
)

// StateDir holds the lock and the record of a change that is in effect.
const StateDir = "/var/lib/blip"

// dropHandle marks the packet drop as ours, so that cleaning up never removes
// traffic control that somebody else set.
const dropHandle = "b11b:"

// Change is something blip breaks. It is written to the state file before it
// is applied, so that "blip clean" can undo it after blip was killed.
type Change struct {
	Lab      string    `json:"lab"`
	TopoFile string    `json:"topo_file"`
	Drop     []End     `json:"drop,omitempty"`   // interfaces that drop all they send
	Down     *End      `json:"down,omitempty"`   // interface that is taken down
	Reboot   *Node     `json:"reboot,omitempty"` // node that is stopped
	Links    []End     `json:"links,omitempty"`  // interfaces of the stopped node
	Created  time.Time `json:"created"`

	path string
}

func (c *Change) String() string {
	if c.Reboot != nil {
		return "stopped node " + c.Reboot.Name
	}
	if c.Down != nil {
		return "disabled interface " + c.Down.String()
	}
	return fmt.Sprintf("packet drop on %s and %s", c.Drop[0], c.Drop[1])
}

// DropLink plans to silently drop all packets on a link, in both directions.
func (l *Lab) DropLink(k Link) *Change {
	return &Change{Lab: l.Name, TopoFile: l.TopoFile, Drop: []End{k.A, k.B}}
}

// LinkDown plans to take a link down at end A. The other end of a veth link
// then loses its carrier, so both routers see the link go down.
func (l *Lab) LinkDown(k Link) *Change {
	return &Change{Lab: l.Name, TopoFile: l.TopoFile, Down: &k.A}
}

// StopNode plans to stop a node.
func (l *Lab) StopNode(n Node) *Change {
	c := &Change{Lab: l.Name, TopoFile: l.TopoFile, Reboot: &n}
	for _, k := range l.LinksOf(n.Name) {
		for _, e := range []End{k.A, k.B} {
			if e.Node == n.Name {
				c.Links = append(c.Links, e)
			}
		}
	}
	return c
}

// Check looks for reasons not to apply the change.
func (c *Change) Check(ctx context.Context) error {
	if c.Down != nil {
		// Restoring sets the interface up, so it must be up to begin with.
		pid, err := PID(ctx, c.Down.Container)
		if err != nil {
			return err
		}
		out, err := netnsOutput(ctx, pid, "ip", "-j", "link", "show", "dev", c.Down.Iface)
		if err != nil {
			return err
		}
		var links []struct {
			Flags []string `json:"flags"`
		}
		if err := json.Unmarshal(out, &links); err != nil {
			return err
		}
		if len(links) != 1 || !slices.Contains(links[0].Flags, "UP") {
			return fmt.Errorf("%s is already down", c.Down)
		}
	}
	for _, e := range c.Drop {
		pid, err := PID(ctx, e.Container)
		if err != nil {
			return err
		}
		h, err := rootQdisc(ctx, pid, e.Iface)
		if err != nil {
			return err
		}
		if h != "0:" && h != "" {
			return fmt.Errorf("%s %w (qdisc handle %s)", e, ErrQdisc, h)
		}
	}
	return nil
}

// Apply records the change and makes it. When it fails halfway, the caller
// must still call Undo.
func (c *Change) Apply(ctx context.Context) error {
	if err := c.save(filepath.Join(StateDir, "state.json")); err != nil {
		return err
	}
	if c.Reboot != nil {
		return c.containerlab(ctx, "stop")
	}
	if c.Down != nil {
		return c.setLink(ctx, "down")
	}
	return c.eachDrop(func(e End) error {
		pid, err := PID(ctx, e.Container)
		if err != nil {
			return err
		}
		_, err = netnsOutput(ctx, pid, "tc", "qdisc", "add", "dev", e.Iface, "root", "handle", dropHandle, "netem", "loss", "100%")
		return err
	})
}

// Undo restores the lab and removes the record. It is safe to call when the
// change was applied only in part or not at all.
func (c *Change) Undo(ctx context.Context) error {
	var err error
	switch {
	case c.Reboot != nil:
		if !c.nodeComplete(ctx) {
			err = c.containerlab(ctx, "start")
		}
	case c.Down != nil:
		err = c.setLink(ctx, "up")
	default:
		err = c.eachDrop(func(e End) error {
			pid, err := PID(ctx, e.Container)
			if err != nil {
				return err
			}
			h, err := rootQdisc(ctx, pid, e.Iface)
			if err != nil || h != dropHandle {
				return err
			}
			_, err = netnsOutput(ctx, pid, "tc", "qdisc", "del", "dev", e.Iface, "root")
			return err
		})
	}
	if err != nil {
		return err
	}
	if c.path == "" {
		return nil
	}
	if err := os.Remove(c.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (c *Change) setLink(ctx context.Context, state string) error {
	pid, err := PID(ctx, c.Down.Container)
	if err != nil {
		return err
	}
	_, err = netnsOutput(ctx, pid, "ip", "link", "set", "dev", c.Down.Iface, state)
	return err
}

// nodeComplete tells whether the node runs with all its links in place.
func (c *Change) nodeComplete(ctx context.Context) bool {
	pid, err := PID(ctx, c.Reboot.Container)
	if err != nil {
		return false
	}
	for _, e := range c.Links {
		if _, err := netnsOutput(ctx, pid, "ip", "link", "show", "dev", e.Iface); err != nil {
			return false
		}
	}
	return true
}

func (c *Change) containerlab(ctx context.Context, action string) error {
	_, err := output(ctx, "containerlab", action, "-t", c.TopoFile, "--node", c.Reboot.Name)
	return err
}

// eachDrop handles both ends at the same time, to keep them close together.
func (c *Change) eachDrop(do func(End) error) error {
	errs := make([]error, len(c.Drop))
	var wg sync.WaitGroup
	for i, e := range c.Drop {
		wg.Go(func() {
			if err := do(e); err != nil {
				errs[i] = fmt.Errorf("%s: %w", e, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func rootQdisc(ctx context.Context, pid int, iface string) (handle string, err error) {
	out, err := netnsOutput(ctx, pid, "tc", "-j", "qdisc", "show", "dev", iface)
	if err != nil {
		return "", err
	}
	var qs []struct {
		Handle string `json:"handle"`
		Root   bool   `json:"root"`
	}
	if err := json.Unmarshal(out, &qs); err != nil {
		return "", err
	}
	for _, q := range qs {
		if q.Root {
			return q.Handle, nil
		}
	}
	return "", nil
}

func (c *Change) save(path string) error {
	c.Created = time.Now()
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	// O_EXCL: never replace the record of another change.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	c.path = path
	_, err = f.Write(append(data, '\n'))
	return errors.Join(err, f.Sync(), f.Close())
}

// Pending returns the change that a killed run left behind, or nil.
func Pending() (*Change, error) {
	path := filepath.Join(StateDir, "state.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c := &Change{path: path}
	if err := json.Unmarshal(data, c); err != nil || (c.Reboot == nil && c.Down == nil && len(c.Drop) != 2) {
		return nil, fmt.Errorf("%s is damaged; check the lab by hand, then delete the file", path)
	}
	return c, nil
}

// Lock makes sure that only one blip works on this machine. The kernel
// releases the lock when the process ends in any way.
func Lock() error {
	if err := os.MkdirAll(StateDir, 0o755); err != nil {
		return err
	}
	fd, err := syscall.Open(filepath.Join(StateDir, "lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		return err
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("another blip is running on this machine")
	}
	return nil
}
