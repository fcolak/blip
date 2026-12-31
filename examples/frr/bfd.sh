#!/bin/bash
# bfd.sh on|off [ms]: BFD on the links between leaves and spines, 300 ms by
# default, with a multiplier of 3. It changes only the running configuration,
# so a reboot of a node removes it.
set -e
ms=${2:-300}
case $1 in
on) cmds=(-c "configure terminal" -c "bfd" -c "profile blip"
          -c "transmit-interval $ms" -c "receive-interval $ms" -c "exit" -c "exit"
          -c "router bgp 100" -c "neighbor underlay bfd" -c "neighbor underlay bfd profile blip") ;;
off) cmds=(-c "configure terminal" -c "router bgp 100" -c "no neighbor underlay bfd") ;;
*) echo "usage: $0 on|off [ms]" >&2; exit 1 ;;
esac
for n in leaf1 leaf2 spine1 spine2; do
  docker exec "clab-blip-frr-$n" vtysh "${cmds[@]}"
done
