#!/bin/bash
# use-spine1.sh: move all traffic to spine1, by shutting the ports of spine2 for
# a few seconds. cEOS uses one spine at a time and does not move traffic back
# after a failure.
set -e
ports() { docker exec clab-blip-ceos-spine2 Cli -p 15 -c "configure
interface Ethernet1-2
$1"; }
ports shutdown
sleep 4
ports "no shutdown"
sleep 25 # until BGP is up again on spine2
