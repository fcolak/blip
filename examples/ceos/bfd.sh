#!/bin/bash
# bfd.sh on|off [ms]: BFD on the links between leaves and spines, 300 ms by
# default, with a multiplier of 3. It changes only the running configuration,
# so a reboot of a node removes it.
set -e
ms=${2:-300}
case $1 in
on) port="bfd interval $ms min-rx $ms multiplier 3"; bgp="neighbor underlay bfd" ;;
off) port="no bfd interval"; bgp="no neighbor underlay bfd" ;;
*) echo "usage: $0 on|off [ms]" >&2; exit 1 ;;
esac
for n in leaf1 leaf2 spine1 spine2; do
  case $n in leaf*) ports=Ethernet2-3 ;; *) ports=Ethernet1-2 ;; esac
  docker exec "clab-blip-ceos-$n" Cli -p 15 -c "configure
interface $ports
$port
router bgp 100
$bgp"
done
