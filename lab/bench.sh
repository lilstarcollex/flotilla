#!/bin/sh
set -eu
. lab/topology.sh
{
 uname -srmo
 grep -m1 'model name' /proc/cpuinfo
 cat /sys/fs/cgroup/cpu.max /sys/fs/cgroup/memory.max
 [ "$(getconf CLK_TCK)" = 100 ]
 getconf CLK_TCK
 go version; iperf3 -v; tc -V; wg --version
 echo "system TCP: $(cat /proc/sys/net/ipv4/tcp_congestion_control)"
 sha256sum /bin/flotilla
 echo "rounds=${ROUNDS:-3} duration=${DURATION:-5} mode=${MODE:-matrix}"
} > "$out/env.txt"

umask 077
wg genkey > "$tmp/skey"
wg genkey > "$tmp/ckey"
sv ip link add wg0 type wireguard
cl ip link add wg0 type wireguard
sv wg set wg0 listen-port 51820 private-key "$tmp/skey" peer "$(wg pubkey < "$tmp/ckey")" allowed-ips 10.74.0.2/32
cl wg set wg0 private-key "$tmp/ckey" peer "$(wg pubkey < "$tmp/skey")" allowed-ips 10.74.0.1/32 endpoint 192.0.2.1:51820
sv ip addr add 10.74.0.1/24 dev wg0
cl ip addr add 10.74.0.2/24 dev wg0
sv ip link set wg0 mtu 1380 up
cl ip link set wg0 mtu 1380 up
nsenter -t "$S" -n iperf3 -s > "$tmp/iperf.log" 2>&1 &
iperfpid=$!;pids="$iperfpid $pids"
sleep 0.1
ready cl 10.74.0.1
sample(){
 awk '{print $1}' /proc/uptime
 awk '$1=="usage_usec" {print $2}' /sys/fs/cgroup/cpu.stat
 for pid in "$cp" "$sp";do
  if [ "$pid" = 0 ];then echo '0 0 0';continue;fi
  awk '{printf "%d ",$14+$15}' "/proc/$pid/stat"
  awk '/^VmRSS:/{rss=$2}/^VmHWM:/{hwm=$2}END{print rss,hwm}' "/proc/$pid/status"
 done
 cl awk '$1=="c1:"{print $10}' /proc/net/dev
 sv awk '$1=="s1:"{print $10}' /proc/net/dev
}
trial(){
 variant=$1
 cp=0;sp=0
 case "$variant" in
 direct) dest=192.0.2.1;;
 wg) dest=10.74.0.1;;
 *)
  dest=10.73.0.1
  batch=10;pad=balanced;congestion=system
  case "$variant" in single)batch=1;;plain)pad=off;;bbr)congestion=bbr;;esac
  for f in "$tmp"/keys/*/config.json;do
   sed -i -E 's/"batch": [0-9]+/"batch": '"$batch"'/;s/"padding": "[a-z]+"/"padding": "'"$pad"'"/' "$f"
   sed -i -E 's/"congestion": "[a-z]+"/"congestion": "'"$congestion"'"/' "$f"
   grep -q '"congestion": "'"$congestion"'"' "$f"
  done
  start_server
  start_client
  ready cl "$dest"
  ;;
 esac
 base="$out/$profile-$variant-$round"
 echo "Starting $base"
 if [ "$profile" = impaired ];then shape "$((1000+round))" "$((2000+round))";fi
 if [ "$profile" = access ];then access;fi
 cl ping -n -c "${PINGS:-60}" -i 0.03 -W 2 "$dest" > "$base.ping"
 for test in $tests;do
  case "$test" in up) set -- ;; down) set -- -R;; udp) set -- -u -b 20M -l 1150;; esac
  sample > "$base-$test.stat"
  cl timeout 35 iperf3 -J -c "$dest" -t "${DURATION:-5}" "$@" > "$base-$test.json" || { cat "$base-$test.json";exit 1; }
  sample >> "$base-$test.stat"
  sleep 0.15
 done
 if [ "$profile" != clean ];then
  linkns tc -s qdisc show dev toC > "$base.netem"
  linkns tc -s qdisc show dev toS >> "$base.netem"
  clean
 fi
 if [ "$cp" != 0 ];then stop_pair;fi
}
for round in $(seq 1 "${ROUNDS:-3}");do
 if [ "${MODE:-matrix}" = tune ];then
  profile=clean;tests="up down"
  if [ $((round%2)) = 1 ];then variants="single balanced plain";else variants="plain balanced single";fi
  for v in $variants;do trial "$v";done
 else
  tests="up down udp"
  case $((round%3)) in 1) variants="direct wg balanced";;2)variants="wg balanced direct";;0)variants="balanced direct wg";;esac
  if [ "${MODE:-matrix}" = cc ];then
   if [ $((round%2)) = 1 ];then variants="balanced bbr";else variants="bbr balanced";fi
  fi
  for profile in clean access impaired;do
   for v in $variants;do trial "$v";done
  done
 fi
done
echo 'BENCH PASS'
