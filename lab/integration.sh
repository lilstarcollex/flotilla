#!/bin/sh
set -eu
. lab/topology.sh
start_server
start_client
nsenter -t "$B" -n flotilla client -config "$tmp/keys/client-2/config.json" >"$out/second.log" 2>&1 &
bp=$!
pids="$bp $pids"
ready cl 10.73.0.1
ready second 10.73.0.1
echo 'Two clients connected'
cl ping -c 3 -i 0.1 -W 1 -M do -s 1352 10.73.0.1
second ping -6 -c 3 -i 0.1 -W 1 -s 1332 fd73::1
cl ping -c 3 -i 0.1 -W 1 198.51.100.2
second ping -c 3 -i 0.1 -W 1 198.51.100.2
sv ping -c 3 -i 0.1 -W 1 10.73.0.2
if cl ping -c 1 -W 0.3 10.73.0.3 >/dev/null;then echo 'peer isolation failed';exit 1;fi
echo 'Disallowed peer destination dropped'
nsenter -t "$T" -n iperf3 -s -1 >"$out/target.log" 2>&1 &
tp=$!;pids="$tp $pids"
sleep 0.1
cl iperf3 -c 198.51.100.2 -t 2 -b 10M -u -l 1100
wait "$tp"
kill "$sp";wait "$sp" || true
sleep 0.5
start_server
ready cl 10.73.0.1;ready second 10.73.0.1
echo 'Both clients recovered after server restart'
shape 127 387
cl ping -c 30 -i 0.05 -W 1 10.73.0.1 -q
clean
stop_pair
kill "$bp";wait "$bp" || true
cat "$out"/*.log
echo 'INTEGRATION PASS'
