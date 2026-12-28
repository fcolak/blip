# blip

`blip` measures failover time in a [containerlab](https://containerlab.dev) topology without a traffic generator. It sends steady probes between Linux hosts, breaks a link or reboots a node, and reports how long each flow was down.

It compares designs and configs on one machine. It does not predict the failover time of real hardware.

## Requirements

- Linux with Docker, containerlab, `iproute2` and `nsenter`, and the `netem` kernel module
- Root, to enter network namespaces and drop packets
- Container-based routers. SR Linux is the first one supported; `blip` never logs in to a router
- IPv4 test hosts, with a route to each other that does not use the management network

## Build

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o blip .
```

`blip` runs only on Linux, but it can be built anywhere.

## Use

See which flows use each link. This breaks nothing:

```bash
sudo ./blip check -t evpn.clab.yml --from host1 --to host2
```

Silently drop all packets on a link:

```bash
sudo ./blip run -t evpn.clab.yml --from host1 --to host2 --fail-link leaf1:e1-49
```

Reboot a spine:

```bash
sudo ./blip run -t evpn.clab.yml --from host1 --to host2 --reboot spine1
```

Test several services and failures, listed in a file such as [examples/tests.yml](examples/tests.yml):

```bash
sudo ./blip run -t evpn.clab.yml -f tests.yml
```

A reboot loses router configuration that was not saved. On SR Linux, run `save startup` first.

| Option | Default | Meaning |
|---|---|---|
| `--flows` | 16 | Flows per test. They differ only in source port, so routers must hash on ports |
| `--interval` | 20ms | Time between probes in one flow. This is also the accuracy |
| `--timeout` | 200s | Longest wait for traffic to return |
| `-o` | `blip-results.json` | Results file, with details for each flow |
| `--json` | off | Print JSON instead of the table |

| Exit code | Meaning |
|---|---|
| 0 | Test finished |
| 1 | Error, such as a host that was not found or loss before the failure |
| 2 | Inconclusive: no flow used the failed part |

## How it measures

- **Outage** is the longest run of lost probes in a flow, times the interval.
- **Failover** is the outage that starts between the failure and the restore. The restore begins once all flows have been loss-free for 5 s.
- **Recovery** is the outage that starts after the restore. The run ends once probes use the restored part again and have been loss-free for 5 s.
- Probes are sent as complete Ethernet frames to the next hop found at the start. Otherwise the ARP checks of the host itself could fail over the broken path, and stop flows that still have a working one.
- If traffic does not return within the timeout, the result is "not recovered", not a number.

A silent link failure drops packets at both ends while the interfaces stay up, so it tests BFD and protocol timers. A reboot stops the container, and neighbors see their links go down at once, so it does not test BFD.

## Tests

`go test ./...` covers the calculation, parsing and packet format. The scripts in [test](test) are for a real lab: `compare.py` checks results against packet captures taken at the receivers, and `bfd.sh` turns BFD on and off in the two-spine SR Linux EVPN lab that `blip` is developed with.

## Cleanup

`blip` restores the lab after a normal run, an error and Ctrl+C. If it was killed, restore the lab with:

```bash
sudo ./blip clean
```
