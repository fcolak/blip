// Command blip measures failover time in a containerlab topology.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/fcolak/blip/internal/lab"
	"github.com/fcolak/blip/internal/probe"
	"github.com/fcolak/blip/internal/report"
	"github.com/fcolak/blip/internal/runner"
	"github.com/fcolak/blip/internal/spec"
)

const version = "0.1.0-dev"

const usage = `blip measures failover time in a containerlab topology.

  blip check   show the paths of the flows and what you can break; breaks nothing
  blip run     break links or reboot nodes and measure the outage
  blip clean   restore the lab after a run was killed
  blip version

Examples:
  sudo blip check -t evpn.clab.yml --from host1 --to host2
  sudo blip run -t evpn.clab.yml --from host1 --to host2 --fail-link leaf1:e1-49
  sudo blip run -t evpn.clab.yml --from host1 --to host2 --link-down leaf1:e1-49
  sudo blip run -t evpn.clab.yml --from host1 --to host2 --reboot spine1
  sudo blip run -t evpn.clab.yml -f tests.yml --repeat 5

Run "blip run -h" for all options.

Exit codes: 0 test finished, 1 error, 2 no flow used the failed part.
`

const (
	exitError        = 1
	exitInconclusive = 2
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(exitError)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	code := 0
	switch cmd {
	case "check", "run":
		code, err = test(cmd, args)
	case "clean":
		err = clean(args)
	case "version", "--version":
		fmt.Println("blip", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	case "_send", "_receive", "_capture": // helper processes, started by blip itself
		err = helper(cmd, args)
	default:
		err = fmt.Errorf("unknown command %q, see blip help", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "blip:", err)
		os.Exit(exitError)
	}
	os.Exit(code)
}

func helper(cmd string, a []string) error {
	num := func(s string) int { n, _ := strconv.Atoi(s); return n }
	run := func(s string) uint32 { n, _ := strconv.ParseUint(s, 10, 32); return uint32(n) }
	switch {
	case cmd == "_capture" && len(a) > 0:
		return probe.Capture(a)
	case cmd == "_receive" && len(a) == 4:
		return probe.Receive(a[0], num(a[1]), a[2], run(a[3]))
	case cmd == "_send" && len(a) == 9:
		interval, err := time.ParseDuration(a[7])
		if err != nil {
			return err
		}
		return probe.Send(probe.Route{Iface: a[0], NextHop: a[1], Src: a[2], Dst: a[3]}, num(a[4]), num(a[5]), num(a[6]), interval, run(a[8]))
	}
	return errors.New("internal command")
}

func test(cmd string, args []string) (int, error) {
	fs := flag.NewFlagSet("blip "+cmd, flag.ContinueOnError)
	var s spec.Spec
	topo := fs.String("t", "", "topology `file` of the running lab (required)")
	file := fs.String("f", "", "tests `file` with host pairs and failures")
	from := fs.String("from", "", "source `host` or host:interface")
	to := fs.String("to", "", "destination `host` or host:interface")
	flows := fs.Int("flows", 16, "flows per test; they differ only in source port")
	format := fs.String("output-format", "text", "`format` of the output: text or json")
	interval := fs.Duration("interval", 20*time.Millisecond, "time between probes in one flow")
	var timeout time.Duration
	var out string
	repeat := 1
	if cmd == "run" {
		fs.Func("fail-link", "silently drop all packets on the link at `node:interface` (repeatable)", func(v string) error {
			s.Fail = append(s.Fail, spec.Failure{Link: v})
			return nil
		})
		fs.Func("link-down", "take the link at `node:interface` down, so that both routers notice (repeatable)", func(v string) error {
			s.Fail = append(s.Fail, spec.Failure{Link: v, Mode: spec.Down})
			return nil
		})
		fs.Func("reboot", "stop and start `node` (repeatable)", func(v string) error {
			s.Fail = append(s.Fail, spec.Failure{Node: v})
			return nil
		})
		fs.DurationVar(&timeout, "timeout", 200*time.Second, "longest wait for traffic to return")
		fs.IntVar(&repeat, "repeat", 1, "`times` to test each failure; shows the lowest, typical and highest outage")
		fs.StringVar(&out, "o", "blip-results.json", "results `file`")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return exitError, nil // the flag package printed it
	}
	asJSON := *format == "json"
	quick := *from != "" || *to != "" || len(s.Fail) > 0
	switch {
	case fs.NArg() > 0:
		return 0, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *topo == "":
		return 0, errors.New("name the topology file with -t")
	case *file != "" && quick:
		return 0, errors.New("use either -f, or --from and --to with the failures")
	case *format != "text" && *format != "json":
		return 0, fmt.Errorf("--output-format must be text or json, not %q", *format)
	case *flows < 1 || *flows > 4000:
		return 0, errors.New("--flows must be between 1 and 4000")
	case *interval < time.Millisecond || *interval > time.Second:
		return 0, errors.New("--interval must be between 1ms and 1s")
	case repeat < 1 || repeat > 100:
		return 0, errors.New("--repeat must be between 1 and 100")
	case cmd == "run" && timeout < 10*time.Second:
		return 0, errors.New("--timeout must be at least 10s, because recovery needs 5s without loss")
	case os.Geteuid() != 0:
		return 0, errors.New("must run as root, to enter network namespaces and drop packets; use sudo")
	}
	if *file != "" {
		data, err := os.ReadFile(*file)
		if err != nil {
			return 0, err
		}
		if s, err = spec.Parse(data); err != nil {
			return 0, fmt.Errorf("%s: %w", *file, err)
		}
	} else {
		s.Tests = []spec.Test{{From: *from, To: *to}}
		if err := s.Validate(); err != nil {
			return 0, err
		}
	}
	if cmd == "run" && len(s.Fail) == 0 {
		return 0, errors.New("nothing to break: give --fail-link, --link-down, --reboot, or a fail list in the tests file")
	}

	if err := lab.Lock(); err != nil {
		return 0, err
	}
	if c, err := lab.Pending(); err != nil {
		return 0, err
	} else if c != nil {
		return 0, fmt.Errorf("an earlier run was killed and left a %s in lab %s; run: sudo blip clean", c, c.Lab)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	signal.Ignore(syscall.SIGPIPE) // "blip run | head" must not end blip while the lab is broken
	l, err := lab.Open(ctx, *topo)
	if err != nil {
		return 0, err
	}
	cfg := runner.Config{Lab: l, Spec: s, Flows: *flows, Interval: *interval, Timeout: timeout, Repeat: repeat, Log: os.Stderr}
	if cmd == "check" {
		c, err := runner.Check(ctx, cfg)
		if c != nil {
			c.Version = version
			if asJSON {
				err = errors.Join(err, report.WriteJSON(os.Stdout, c))
			} else {
				report.CheckText(os.Stdout, *c)
			}
		}
		return 0, err
	}

	code := 0
	res := report.File{Version: version, Lab: l.Name, Started: time.Now()}
	err = runner.Run(ctx, cfg, func(o report.Outcome) {
		res.Results = append(res.Results, o.Results...)
		res.Summary = append(res.Summary, report.Summarize(o.Results)...)
		for _, one := range o.Results {
			if one.Status == report.Inconclusive {
				code = exitInconclusive
			}
		}
		if !asJSON {
			if o.Results[len(o.Results)-1].Run > 1 {
				report.RepeatText(os.Stdout, o)
			} else {
				report.RunText(os.Stdout, o)
			}
		}
	}, func(w string) {
		res.Warnings = append(res.Warnings, w)
		fmt.Fprintln(os.Stderr, "warning:", w)
	})
	if len(res.Results) > 0 { // also keeps finished tests when a later one fails
		if serr := save(out, res); serr != nil {
			err = errors.Join(err, serr)
		} else {
			fmt.Fprintf(os.Stderr, "Details for each flow are in %s\n", out)
		}
		if asJSON {
			err = errors.Join(err, report.WriteJSON(os.Stdout, res))
		}
	}
	return code, err
}

func save(path string, res report.File) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	// blip runs under sudo, but the file should belong to the user.
	if uid, err := strconv.Atoi(os.Getenv("SUDO_UID")); err == nil {
		if gid, err := strconv.Atoi(os.Getenv("SUDO_GID")); err == nil {
			f.Chown(uid, gid)
		}
	}
	return errors.Join(report.WriteJSON(io.Writer(f), res), f.Close())
}

func clean(args []string) error {
	if len(args) > 0 {
		return errors.New("blip clean takes no arguments")
	}
	if os.Geteuid() != 0 {
		return errors.New("must run as root; use sudo")
	}
	if err := lab.Lock(); err != nil {
		return err
	}
	c, err := lab.Pending()
	if err != nil {
		return err
	}
	if c == nil {
		fmt.Println("nothing to clean")
		return nil
	}
	fmt.Printf("lab %s: undoing %s\n", c.Lab, c)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := c.Undo(ctx); err != nil {
		return err
	}
	fmt.Println("restored")
	return nil
}
