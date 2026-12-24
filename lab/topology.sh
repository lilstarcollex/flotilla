#!/bin/sh
# Sourced only inside a disposable, offline Docker container.
set -eu
# veth teardown after the preceding test may be asynchronous.
for i in $(seq 1 30);do
 [ "$(ls /sys/class/net)" = lo ] && break
 sleep 0.1
done
[ -f /.dockerenv ] && [ -c /dev/net/tun ] && [ "$(ls /sys/class/net)" = lo ] || {
 echo 'This lab requires an offline Docker container with TUN.' >&2; exit 1;
}
export GOMAXPROCS=2
tmp=$(mktemp -d)
out=${OUT:-/tmp/results}
mkdir -p "$out"
pids=""
cleanup() {
 for p in $pids; do kill "$p" 2>/dev/null || true; done
 wait || true
 ip link del fl0 2>/dev/null || true
 ip link del wg0 2>/dev/null || true
}
trap cleanup EXIT
trap 'exit 1' INT TERM
S=$$
[ "$(cat /proc/sys/net/ipv4/ip_forward)" = 1 ]
for name in client second target link; do
 unshare -n sleep 1800 &
 pid=$!
 pids="$pid $pids"
 case "$name" in
 client) C=$pid;; second) B=$pid;; target) T=$pid;; link) L=$pid;;
 esac
done
sleep 0.2
for pid in $pids; do
 [ "$(readlink /proc/$pid/ns/net)" != "$(readlink /proc/self/ns/net)" ]
 nsenter -t "$pid" -n ip link set lo up
done
sv(){ nsenter -t "$S" -n "$@"; }
cl(){ nsenter -t "$C" -n "$@"; }
second(){ nsenter -t "$B" -n "$@"; }
target(){ nsenter -t "$T" -n "$@"; }
linkns(){ nsenter -t "$L" -n "$@"; }
pair(){
 ip link add "$1" netns "$2" type veth peer name "$3" netns "$4"
 nsenter -t "$2" -n ip addr add "$5/30" dev "$1"
 nsenter -t "$4" -n ip addr add "$6/30" dev "$3"
 nsenter -t "$2" -n ip link set "$1" up
 nsenter -t "$4" -n ip link set "$3" up
}
if [ "${MODE:-matrix}" = tune ];then
 pair s1 "$S" c1 "$C" 192.0.2.1 192.0.2.2
else
 # Shape at the receiving end via a separate forwarding bridge. Local
 # sender socket queuing should not substitute for simulated link delay.
 ip link add s1 netns "$S" type veth peer name toS netns "$L"
 ip link add c1 netns "$C" type veth peer name toC netns "$L"
 linkns ip link add br0 type bridge
 for dev in toS toC; do
  linkns ip link set "$dev" master br0
  linkns ip link set "$dev" up
  linkns ethtool -K "$dev" tso off gso off gro off >/dev/null
 done
 linkns ip link set br0 up
 sv ip addr add 192.0.2.1/30 dev s1
 cl ip addr add 192.0.2.2/30 dev c1
 sv ip link set s1 up
 cl ip link set c1 up
fi
pair s2 "$S" c2 "$B" 192.0.2.5 192.0.2.6
pair s3 "$S" t1 "$T" 198.51.100.1 198.51.100.2
second ip route add 192.0.2.1/32 via 192.0.2.5
target ip route add 10.73.0.0/24 via 198.51.100.1
for dev in s1 c1; do
 if [ "$dev" = s1 ]; then ns=$S; else ns=$C; fi
 nsenter -t "$ns" -n ethtool -K "$dev" tso off gso off gro off >/dev/null
done
tun(){
 "$1" ip tuntap add dev fl0 mode tun user "${TUN_OWNER:-0}"
 "$1" ip addr add "10.73.0.$2/24" dev fl0
 "$1" ip -6 addr add "fd73::$2/64" dev fl0 nodad
 "$1" ip link set fl0 mtu 1380 up
}
tun sv 1; tun cl 2; tun second 3
cl ip route add 198.51.100.2/32 dev fl0
second ip route add 198.51.100.2/32 dev fl0
flotilla init -dir "$tmp/keys" -host 192.0.2.1 -peers 2 -networks 10.73.0.1/32,fd73::1/128,198.51.100.2/32
start_server(){
 nsenter -t "$S" -n flotilla server -config "$tmp/keys/server/config.json" >>"$out/server.log" 2>&1 &
 sp=$!
 pids="$sp $pids"
 sleep 0.15
 kill -0 "$sp"
}
start_client(){
 nsenter -t "$C" -n flotilla client -config "$tmp/keys/client-1/config.json" >>"$out/client.log" 2>&1 &
 cp=$!
 pids="$cp $pids"
}
ready(){
 for i in $(seq 1 12); do
  if "$1" ping -c 1 -W 0.3 -q "$2" >/dev/null 2>&1; then return; fi
  sleep 0.15
 done
 cat "$out"/*.log; return 1
}
stop_pair(){
 kill "$cp" "$sp"
 wait "$cp" || true; wait "$sp" || true
}
shape(){
 linkns tc qdisc replace dev toC root netem limit 256 delay 12ms 3ms loss random 0.5% rate 100mbit seed "$1"
 linkns tc qdisc replace dev toS root netem limit 256 delay 12ms 3ms loss random 0.5% rate 100mbit seed "$2"
}
access(){
 for dev in toC toS;do
  linkns tc qdisc replace dev "$dev" root netem limit 256 delay 12ms rate 100mbit
 done
}
clean(){
 linkns tc qdisc del dev toC root
 linkns tc qdisc del dev toS root
}
