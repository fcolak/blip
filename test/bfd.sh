#!/bin/bash
# bfd.sh on|off: BFD (300 ms x 3) on the underlay links of the EVPN test lab.
# Changes only the running configuration, so a reboot of a node removes it.
set -e
declare -A ports=([leaf1]="49 50" [leaf2]="49 50" [spine1]="1 2" [spine2]="1 2")
for n in "${!ports[@]}"; do
  {
    for p in ${ports[$n]}; do
      if [ "$1" = on ]; then
        echo "set / bfd subinterface ethernet-1/$p.0 admin-state enable desired-minimum-transmit-interval 300000 required-minimum-receive 300000 detection-multiplier 3"
      else
        echo "delete / bfd subinterface ethernet-1/$p.0"
      fi
    done
    if [ "$1" = on ]; then
      echo "set / network-instance default protocols bgp group underlay failure-detection enable-bfd true"
    else
      echo "delete / network-instance default protocols bgp group underlay failure-detection"
    fi
    echo "commit now"
  } | docker exec -i "$n" sr_cli -ed 2>&1 | sed "s/^/$n: /" &
done
wait
