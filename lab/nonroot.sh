#!/bin/sh
set -eu
TUN_OWNER=65534
. lab/topology.sh
# Each process gets a separate profile. No privilege grant on the executable.
flotilla init -dir "$tmp/nr" -host 192.0.2.1 -port 8443
chmod 711 "$tmp" "$tmp/nr"
chown -R 65534:65534 "$tmp/nr/server" "$tmp/nr/client-1"
export PROFILE="$tmp/nr"
nsenter -t "$S" -n su -s /bin/sh -c 'exec flotilla server -config "$PROFILE/server/config.json"' nobody >"$out/server.log" 2>&1 &
sp=$!;pids="$sp $pids"
sleep 0.15
nsenter -t "$C" -n su -s /bin/sh -c 'exec flotilla client -config "$PROFILE/client-1/config.json"' nobody >"$out/client.log" 2>&1 &
cp=$!;pids="$cp $pids"
ready cl 10.73.0.1
for pid in "$sp" "$cp";do
 grep -E '^(Name|Uid|CapEff):' "/proc/$pid/status"
 [ "$(awk '/^Uid:/{print $3}' "/proc/$pid/status")" = 65534 ]
 [ "$(awk '/^CapEff:/{print $2}' "/proc/$pid/status")" = 0000000000000000 ]
done
cl ping -6 -c 3 -i 0.1 -W 1 -q fd73::1
stop_pair
cat "$out"/server.log "$out"/client.log
echo 'NONROOT PASS'
