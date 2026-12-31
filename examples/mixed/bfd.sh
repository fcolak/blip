#!/bin/bash
# bfd.sh on|off: BFD on the links between leaves and spines. Both vendors are
# asked for 300 ms x 3, but the SR Linux 25.10 container never runs BFD faster
# than 1 s. It changes only the running configuration, so a reboot removes it.
set -e
case $1 in on|off) ;; *) echo "usage: $0 on|off" >&2; exit 1 ;; esac
p=clab-blip-mixed
srl() { # node ports...
  local n=$1 i; shift
  {
    for i in "$@"; do
      if [ "$mode" = on ]; then
        echo "set / bfd subinterface ethernet-1/$i.0 admin-state enable desired-minimum-transmit-interval 300000 required-minimum-receive 300000 detection-multiplier 3"
      else
        echo "delete / bfd subinterface ethernet-1/$i.0"
      fi
    done
    if [ "$mode" = on ]; then
      echo "set / network-instance default protocols bgp group underlay failure-detection enable-bfd true"
    else
      echo "delete / network-instance default protocols bgp group underlay failure-detection"
    fi
    echo "commit now"
  } | docker exec -i "$p-$n" sr_cli -ed
}
frr() {
  if [ "$mode" = on ]; then
    docker exec "$p-$1" vtysh -c "configure terminal" -c "bfd" -c "profile blip" \
      -c "transmit-interval 300" -c "receive-interval 300" -c "exit" -c "exit" \
      -c "router bgp 100" -c "neighbor underlay bfd" -c "neighbor underlay bfd profile blip"
  else
    docker exec "$p-$1" vtysh -c "configure terminal" -c "router bgp 100" -c "no neighbor underlay bfd"
  fi
}
mode=$1
srl leaf1 49 50
srl spine1 1 2
frr leaf2
frr spine2
