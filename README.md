# blip

`blip` measures failover time in a [containerlab](https://containerlab.dev) topology without a traffic generator. It sends steady probes between Linux hosts, breaks a link or reboots a node, and reports how long each flow was down.

It compares designs and configs on one machine. It does not predict the failover time of real hardware.

## Requirements

- Linux with Docker, containerlab, `iproute2` and `nsenter`, and the `netem` kernel module
- Root, to enter network namespaces and drop packets
- Container-based routers. Tested with Nokia SR Linux, FRR and Arista cEOS, see [what is tested](#what-is-tested). `blip` never logs in to a router
- IPv4 test hosts, with a route to each other that does not use the management network

## What is tested

How long traffic was down, typical value, or the highest where it says "or less". All in EVPN/VXLAN labs with two spines, on one Linux machine with 2 CPUs. The link failures are on a link between a leaf and a spine.

| Failure | Nokia SR Linux 25.10.4 | FRR 10.7.1 | SR Linux and FRR mixed | Arista cEOS 4.37.1F |
|---|---|---|---|---|
| Silent link failure, BFD on | 2.96 s | 0.78 s | 2.3 s | 0.84 s |
| Silent link failure, BFD off | 78.7 s | 19.3 s | 80.7 s | 79.9 s |
| Link down | 20 ms | no loss | 20 ms | 100 ms |
| Spine reboot | 40 ms or less | 60 ms or less, with a [route-map](#outages-when-a-spine-returns) | 80 ms or less, with a [route-map](#outages-when-a-spine-returns) | 150 ms or less |
| Leaf reboot, host on two leaves | works, [see below](#rebooting-a-leaf) | not tested | not tested | not tested |
| Lab files | [multihoming](examples/multihoming) | [frr](examples/frr) | [mixed](examples/mixed) | [ceos](examples/ceos) |

The mixed column is for the link between SR Linux and FRR. The first four SR Linux results are from a two-leaf lab that is not in this repository. Details are under [Silent failure or link down?](#silent-failure-or-link-down) and [Other vendors](#other-vendors-frr-and-arista).

Limits of the [cEOS tests](#arista-ceos): 4 flows per direction, and one spine carries all traffic at a time. No traffic moved back to a spine that returned, so it is not shown that this is without loss.

Not tested: other vendors, routers that run as virtual machines, and IPv6.

## Build

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o blip .
```

`blip` runs only on Linux, but it can be built anywhere.

## Use

The examples use a lab with two leaves and two spines. Traffic between the hosts can take either spine:

```
              spine1
            /        \
host1 - leaf1        leaf2 - host2
            \        /
              spine2
```

### 1. See what is worth breaking

`blip check` breaks nothing. It shows the paths between two hosts, and what you can break on them:

```bash
sudo ./blip check -t evpn.clab.yml --from host1 --to host2
```

```
Test host1-host2: host1 (192.168.100.1) to host2 (192.168.100.2)
  The hosts reach each other, and no packets were lost.

  Paths taken by the 16 flows (like separate connections, each with its own source port):
    8 flows   host1 > leaf1 > spine1 > leaf2 > host2
    8 flows   host1 > leaf1 > spine2 > leaf2 > host2

  What you can break with "blip run", and how many flows it hits:
    --fail-link leaf1:e1-49   link leaf1 - spine1   8 of 16 flows
    --fail-link leaf1:e1-50   link leaf1 - spine2   8 of 16 flows
    --fail-link leaf2:e1-49   link leaf2 - spine1   8 of 16 flows
    --fail-link leaf2:e1-50   link leaf2 - spine2   8 of 16 flows
    --reboot spine1           node spine1           8 of 16 flows
    --reboot spine2           node spine2           8 of 16 flows

  --fail-link drops packets silently. Use --link-down instead to take the link down,
  so that both routers notice at once.
```

How to read it:

- **Flows.** `blip` sends 16 streams of small packets, like 16 separate connections. Routers with several equal paths (ECMP) put each flow on one of them, so many flows show all paths.
- **Paths taken.** Here the routers split the flows evenly: 8 go through spine1 and 8 through spine2. If all flows take one path, the routers do not balance on UDP ports, or there is only one path.
- **What you can break.** Each line is an option for `blip run`. "8 of 16 flows" means that breaking it should hit those 8 flows, which then have to move to the other spine. The other 8 should not notice.
- **What is left out.** Links that no flow uses, because breaking them shows nothing. Also everything that all traffic needs, such as the link from host1 to leaf1 or leaf1 itself: there is no second path, so there is no failover to measure.

### 2. Break it and measure

Silently drop all packets on a link:

```bash
sudo ./blip run -t evpn.clab.yml --from host1 --to host2 --fail-link leaf1:e1-49
```

Take the link down, as if a cable were pulled:

```bash
sudo ./blip run -t evpn.clab.yml --from host1 --to host2 --link-down leaf1:e1-49
```

Or reboot a spine:

```bash
sudo ./blip run -t evpn.clab.yml --from host1 --to host2 --reboot spine1
```

A run can take a few minutes. `blip` says what it is doing, then prints the result. This one is for a test named l2:

```
Result: all packets dropped on link leaf1:e1-49 - spine1:e1-1

  Test l2
    Before          8 of 16 flows used this link
    Link broken     8 flows lost traffic, the longest outage was 79.32 s
    Link restored   no traffic lost
```

How to read it:

- **Before:** how many flows used the link when everything still worked. Only these should be hit.
- **Link broken:** how many flows lost traffic, and how long the worst one was down until the routers moved it to another path. This is the failover time. Here BFD was off, so the routers noticed only when the BGP hold timer ran out.
- **Link restored:** traffic lost when the link came back and flows moved again. "No traffic lost" is the best result.

For a reboot the lines say "Node stopped" and "Node started":

```
Result: node spine1 rebooted

  Test l2
    Before         8 of 16 flows used this node
    Node stopped   no traffic lost
    Node started   no traffic lost
```

This is much faster, because a stopping node takes its links down and the leaves notice at once. Traffic moved before a single packet was lost; other runs in the same lab lost up to 40 ms. A silent failure gives no such sign.

Other results you may see:

| Output | Meaning |
|---|---|
| `N flows did not recover within 3m20s` | Traffic did not return in time. There is no outage time, because the end was never seen |
| `Inconclusive: none of the 16 flows used this link` | Nothing was measured. Pick a link that `blip check` lists |
| `N of them did not use this link` | The failure also hit flows on other paths, which is worth a closer look |

### BFD in the SR Linux container

The SR Linux 25.10.4 container accepts a BFD interval below 1 s, but still runs BFD at 1 s. With a multiplier of 3, it detects a silent failure 3 s after the last BFD packet, so expect an outage of about 2 to 3 s, whatever shorter interval you set. To see the real interval, look at `active-receive-interval` on the router:

```
info from state bfd network-instance default
```

### Saved configuration

A reboot loses router configuration that was not saved. On SR Linux, run `save startup` first.

### 3. Repeat it

One run can mislead, because the outage depends on when the link breaks. Routers notice a silent failure a fixed time after the last keepalive or BFD packet, and that packet may have come just now or a while ago. `--repeat` runs the same test several times and shows how much the outage varies:

```bash
sudo ./blip run -t evpn.clab.yml --from host1 --to host2 --fail-link leaf1:e1-49 --repeat 5
```

```
Result of 5 runs: all packets dropped on link leaf1:e1-49 - spine1:e1-1

  Test l2
    8 of 16 flows used this link, and 8 lost traffic when it failed.

    Longest outage of a run:
                    lowest   typical   highest
    Link broken     2.32 s   2.96 s    3.02 s
    Link restored   none     none      none

  "Typical" is the middle value: half of the runs were shorter and half were longer.
```

How to read it: this was with BFD on. In the luckiest of the five runs traffic was down for 2.32 s, in the unluckiest for 3.02 s. When you compare two designs, compare their typical values, and look at the highest value for the worst case you saw.

Before it breaks the link, each run waits for a random time of up to 30 s. Without that, all runs would break it at about the same point between two BGP keepalives and look more alike than they are. Runs in which traffic did not recover are counted separately and left out of these numbers.

If you press Ctrl+C, `blip` restores the lab and still shows the runs that were finished.

### Silent failure or link down?

Failover has two parts: the routers must notice the failure, then move traffic to another path. The two link failures let you tell them apart:

- `--link-down`: both routers see the interface go down at once, so nearly all of the outage is moving traffic.
- `--fail-link`: packets are dropped but the interfaces stay up, so the routers must also notice by themselves, through BFD or the BGP hold timer.

The difference between the two is the detection time. The same link in our lab, tested with `--repeat`:

| Failure | Lowest | Typical | Highest |
|---|---|---|---|
| `--link-down` (5 runs) | 20 ms | 20 ms | 20 ms |
| `--fail-link`, BFD on (5 runs) | 2.32 s | 2.96 s | 3.02 s |
| `--fail-link`, BFD off (4 runs) | 75.02 s | 78.69 s | 87.44 s |

An outage of 20 ms is a single lost packet at the default interval, so the real time can be shorter. Use a shorter `--interval`, such as 5ms, to measure it more finely. If the lab cannot carry that many packets, `blip` reports loss before it breaks anything.

### Rebooting a leaf

A leaf can only be tested when its host is connected to a second leaf. [examples/multihoming](examples/multihoming) is a small SR Linux lab for that: host1 has one LACP bond to leaf1 and leaf2 (EVPN multihoming, all-active), and host2 is behind leaf3.

```bash
sudo ./blip run -t multihoming.clab.yml -f tests.yml
```

```
Result: node leaf1 rebooted

  Test to-host1
    Before         8 of 16 flows used this node
    Node stopped   8 flows lost traffic, the longest outage was 2.42 s
    Node started   no traffic lost

  Test from-host1
    Before         8 of 16 flows used this node
    Node stopped   2 flows lost traffic, the longest outage was 20 ms
    Node started   8 flows lost traffic, the longest outage was 65.34 s
```

Test both directions, because they fail in different ways. The long outage here is not from the failure but from the return of the leaf: its port to host1 came up long before its BGP session to the spine, so host1 sent traffic to a leaf that could not forward it yet.

SR Linux has a setting for this, `reload-delay`: after a reboot it keeps the port to the host off for a number of seconds. Set it on both leaves, only on the ports to multihomed hosts, and save it so that it survives the reboot:

```
set / interface ethernet-1/1 ethernet reload-delay 120
```

Loss from host1 when leaf1 returned, two reboots each:

| | Run 1 | Run 2 |
|---|---|---|
| Without `reload-delay` | 38.34 s | 50.56 s |
| With `reload-delay 120` | 20 ms | 20 ms |

It is a fixed time and does not watch BGP, so choose it longer than your leaf needs to get its routes back.

A bond must spread flows by port, or all flows use one link. On Linux that is `xmit_hash_policy layer3+4`.

### Other vendors: FRR and Arista

`blip` works the same with [FRR](https://frrouting.org), an open-source router for Linux, and with Arista cEOS. Three example labs have the same shape as the one above, two leaves and two spines:

- [examples/frr](examples/frr): all four routers run FRR. An FRR router needs only about 30 MB of memory.
- [examples/mixed](examples/mixed): leaf1 and spine1 run SR Linux, leaf2 and spine2 run FRR.
- [examples/ceos](examples/ceos): all four routers run Arista cEOS. See [below](#arista-ceos) for the image and the options to use.

```bash
cd examples/frr
sudo containerlab deploy -t frr.clab.yml
./bfd.sh on
sudo ../../blip run -t frr.clab.yml -f tests.yml --repeat 5
```

How long traffic was down, typical value of 3 to 5 runs (lowest to highest in brackets). SR Linux 25.10.4, FRR 10.7.1, cEOS 4.37.1F:

| Failure | All SR Linux | All FRR | Mixed, link SR Linux - FRR | All Arista cEOS |
|---|---|---|---|---|
| Silent, BFD on | 2.96 s (2.32 to 3.02) | 0.78 s (0.72 to 0.96) | 2.3 s (2.22 to 2.88) | 0.84 s (0.76 to 0.92) |
| Silent, BFD off | 78.7 s (75 to 87.4) | 19.3 s (4.84 to 77.2), 9 runs | 80.7 s (76.1 to 89.9) | 79.9 s (69.5 to 89.7) |
| Link down | 20 ms | no loss | 20 ms, and 120 ms from host2 | 100 ms (80 to 140) |

This is traffic from host1 to host2. In the mixed lab traffic from host2 was measured too, and is named where it differs much.

What the numbers mean:

- **BFD.** All routers were asked for a packet every 300 ms. FRR and cEOS do that, so they notice a failure about 0.9 s after the last BFD packet. The SR Linux container never goes below 1 s. Between the two, the slower one decides: they agree on 1 s and notice after 3 s. The FRR - FRR link in the mixed lab still took under 1 s.
- **FRR without BFD.** The outage varies a lot, because Linux itself can be faster than BGP. When a neighbor no longer answers ARP, Linux stops using it if the route has a second next hop. In our 9 runs traffic was back after 5 to 46 s seven times, and after more than 75 s twice. Where there is no second next hop, such as on a spine, only the BGP hold timer helps (62 to 70 s in the mixed lab). Do not count on ARP; use BFD.

#### Outages that only show in one direction

When the link between leaf1 and spine1, both SR Linux, fails silently in the mixed lab with BFD on, traffic from host1 is down for 2.5 s, but traffic from host2 for 5.16 s (3.38 to 6.38).

The reason is that SR Linux waits before it passes on bad news. After spine1 notices the failure, it tells leaf2 only at the next BGP update, which it sends to a neighbor at most every 5 s by default. With this setting on spine1, the 5.16 s became 3.36 s:

```
set / network-instance default protocols bgp group underlay timers minimum-advertisement-interval 1
```

#### Outages when a spine returns

An FRR leaf can send traffic to a returning spine too early. FRR keeps the old pair of paths when a link fails, and uses both again as soon as the link is up, although BGP is not up yet. Until the spine has its own routes, it drops the traffic.

The example labs avoid this. The FRR leaves give all paths the same bandwidth value, so that FRR treats one path and two paths as different, and adds the spine only when BGP says so:

```
route-map equal-weight permit 10
 set extcommunity bandwidth 1000
!
router bgp 100
 address-family ipv4 unicast
  neighbor underlay route-map equal-weight in
```

Typical outage when the spine returns after a reboot, three reboots each:

| Spine that returns | Traffic | Without the route-map | With it |
|---|---|---|---|
| All FRR: spine1 | from host1 | 2.14 s (1.38 to 2.24) | no loss |
| All FRR: spine1 | from host2 | 3.38 s (2.14 to 3.54) | no loss |
| Mixed: spine1 (SR Linux) | from host2 | 35.1 s (34.9 to 35.4) | no loss |
| Mixed: spine2 (FRR) | from host2 | 7.9 s (7.42 to 17.6) | no loss |

In the mixed lab traffic from host1 lost nothing either way, because its leaf runs SR Linux. The all-FRR numbers were measured while another lab was running on the same machine. The route-map did not make the other failures slower: with BFD a silent failure still took about 0.7 to 1 s. The other FRR results above were measured without it.

To balance over both spines, an FRR router needs two Linux settings, which are explained in [frr.clab.yml](examples/frr/frr.clab.yml).

#### Arista cEOS

The image is not public. Download cEOS-lab from [arista.com](https://www.arista.com), which needs a free account, and import it under the name that [ceos.clab.yml](examples/ceos/ceos.clab.yml) uses. Each router needs about 1 GB of memory.

```bash
docker import cEOS-lab-4.37.1F.tar.xz ceosimage:4.37.1F
cd examples/ceos
sudo containerlab deploy -t ceos.clab.yml --max-workers 1
./bfd.sh on
./use-spine1.sh
sudo ../../blip run -t ceos.clab.yml -f tests.yml --flows 4 --timeout 30s
```

Name a port as the router does, `leaf1:Ethernet2`, or as the topology file does, `leaf1:eth2`.

cEOS forwards packets in software, and differs from the other routers in three ways:

- **It is slow.** On our machine with 2 CPUs, all packets were lost at the default of 16 flows every 20 ms, with two tests at once. With `--flows 4` nothing was lost.
- **It uses one spine at a time.** BGP has two equal paths, but in this version all tunnel traffic took the same one, even 200 flows with different ports. So a failure on that path hits every flow, and a failure on the other path hits none.
- **It does not move traffic back.** After a failure, traffic stays on the other spine when the failed part returns. `blip` then waits until the timeout and says that the flows "did not recover", although no packet was lost after the restore. For the same reason, test one failure at a time and without `--repeat`: the next run would find no traffic on the link. Before each run, `./use-spine1.sh` moves traffic back to spine1 by shutting the ports of spine2 for a few seconds. Without BFD, use `--timeout 120s`, because failover alone can take 90 s.

Traffic from host2 was down about as long as in the table: 0.78 s (0.68 to 0.98) with BFD, 67.2 s (66.4 to 88.7) without, and 60 ms (20 to 100) for a link that goes down. When spine1 was rebooted, traffic was down for at most 150 ms when it stopped, and nothing was lost when it returned, in three reboots. That does not show that a returning spine is always safe, because no traffic moved back to it.

### Several tests at once

List services and failures in a file, such as [examples/tests.yml](examples/tests.yml). Failures run one after another, and all tests are measured during each:

```bash
sudo ./blip run -t evpn.clab.yml -f tests.yml
```

### JSON

`--output-format json` prints JSON instead of text, for `check` and `run`. Progress messages go to stderr, so the output can be piped:

```bash
sudo ./blip check -t evpn.clab.yml --from host1 --to host2 --output-format json | jq '.tests[].can_break'
```

`blip run` also always writes a results file with the times of each flow.

### Options

| Option | Default | Meaning |
|---|---|---|
| `--flows` | 16 | Flows per test. They differ only in source port, so routers must balance on ports |
| `--interval` | 20ms | Time between packets in one flow. This is also the accuracy |
| `--output-format` | text | `text` or `json` |
| `--timeout` | 200s | `run` only: longest wait for traffic to return |
| `--repeat` | 1 | `run` only: how often to test each failure |
| `-o` | `blip-results.json` | `run` only: results file, with details for each flow |

| Exit code | Meaning |
|---|---|
| 0 | Test finished |
| 1 | Error, such as a host that was not found or loss before the failure |
| 2 | Inconclusive: no flow used the failed part |

## How it measures

- **Warm-up.** `blip` does not count the first 2 s, in which the lab learns the hosts' addresses. If probes are still being lost after that, it waits up to 15 s for 3 s without loss, and prints a note about what it left out. If the loss does not stop, it reports it and breaks nothing.
- **Lost** also means later than 0.5 s. A machine that is too busy delays probes that long, so close other heavy programs if `blip` reports loss in a healthy lab.
- **Outage** is the longest run of lost probes in a flow, times the interval.
- **Failover** is the outage that starts between the failure and the restore. The restore begins once all flows have been loss-free for 5 s.
- **Recovery** is the outage that starts after the restore. The run ends once probes use the restored part again and have been loss-free for 5 s.
- Probes are sent as complete Ethernet frames to the next hop found at the start. Otherwise the ARP checks of the host itself could fail over the broken path, and stop flows that still have a working one.
- If traffic does not return within the timeout, the result is "not recovered", not a number.

A silent link failure drops packets at both ends while the interfaces stay up, so it tests BFD and protocol timers. A reboot stops the container, and neighbors see their links go down at once, so it does not test BFD.

## Tests

`go test ./...` covers the calculation, parsing and packet format. The scripts in [test](test) are for a real lab: `compare.py` checks results against packet captures taken at the receivers, and `bfd.sh` turns BFD on and off in the two-spine SR Linux EVPN lab that `blip` is developed with. The FRR, mixed and cEOS labs in [examples](examples) have their own `bfd.sh`.

## Cleanup

`blip` restores the lab after a normal run, an error and Ctrl+C. If it was killed, restore the lab with:

```bash
sudo ./blip clean
```
