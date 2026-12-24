#!/bin/sh
set -eu
. lab/topology.sh
start_server;start_client
ready cl 10.73.0.1
echo 'Initial connection ready, checking 25 s idle'
sleep 25
ready cl 10.73.0.1
[ "$(grep -c 'connected HTTP/2' "$out/client.log")" -eq 1 ]
echo 'Idle session retained, blocking both directions for 42 s'
for dev in toS toC;do linkns tc qdisc replace dev "$dev" root netem loss 100%;done
if cl ping -c 2 -i 0.1 -W 0.5 10.73.0.1 >/dev/null;then echo 'Interruption not effective';exit 1;fi
sleep 42
for dev in toS toC;do linkns tc -s qdisc show dev "$dev";done
clean
start=$(cut -d' ' -f1 /proc/uptime)
for i in $(seq 1 100);do
 if cl ping -c 1 -W 0.3 -q 10.73.0.1 >/dev/null;then break;fi
 sleep 0.1
done
ready cl 10.73.0.1
awk -v start="$start" '{printf "Recovered after restoring path in %.2f s\n",$1-start}' /proc/uptime
[ "$(grep -c 'connected HTTP/2' "$out/client.log")" -ge 2 ]
cl ping -c 10 -i 0.05 -W 1 -q 198.51.100.2
stop_pair
cat "$out"/client.log "$out"/server.log
echo 'RECOVERY PASS'
