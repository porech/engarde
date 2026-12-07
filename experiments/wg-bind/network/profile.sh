#!/bin/sh
# Run only inside a disposable Linux container or OpenWrt VM with NET_ADMIN
# and namespace support. The test temporarily configures a default tunnel.
set -eu
tmp=$(mktemp -d)
tag=$$
ns=egtest$tag
hub=eh$tag
edge=ee$tag
a=ea$tag
b=eb$tag
ar=er$tag
br=es$tag
mkdir -p "$tmp/keys"
umask 077
hub_run() { ip netns exec "$ns" "$@"; }
remove_firewall_rule() {
	if [ -f /etc/openwrt_release ]; then
		for handle in $(nft -a list chain inet fw4 input | awk -v tag="eg-test-$tag" 'index($0,tag){print $NF}'); do
			nft delete rule inet fw4 input handle "$handle"
		done
	fi
}
cleanup() {
	remove_firewall_rule
	ip -4 rule del pref 31234 table main suppress_prefixlength 0 2>/dev/null || true
	if [ -e "/sys/class/net/$edge" ]; then wg-engarde down "$tmp/$edge.conf" || true; fi
	if hub_run test -e "/sys/class/net/$hub" 2>/dev/null; then hub_run wg-engarde down "$tmp/$hub.conf" || true; fi
	ip netns del "$ns" 2>/dev/null || true
	ip link del "$a" 2>/dev/null || true
	ip link del "$b" 2>/dev/null || true
	rm -rf "$tmp"
}
ip netns add "$ns"
trap cleanup EXIT
trap 'exit 1' INT TERM
hub_run ip link set lo up
add_line() {
	ip link add "$1" type veth peer name "$2"
	ip link set "$2" netns "$ns"
	ip addr add "198.18.$3.2/24" dev "$1"
	hub_run ip addr add "198.18.$3.1/24" dev "$2"
	ip link set "$1" up
	hub_run ip link set "$2" up
}
add_line "$a" "$ar" 21
if [ "${DISCOVERY:-0}" != 1 ]; then add_line "$b" "$br" 22; fi
for role in client server; do wg genkey > "$tmp/keys/$role"; wg pubkey < "$tmp/keys/$role" > "$tmp/keys/$role.pub"; done
wg genpsk > "$tmp/keys/psk"
cat > "$tmp/$hub.conf" <<END
[Interface]
PrivateKey = $(cat "$tmp/keys/server")
Address = 10.77.0.1/32, fd13::1/128
ListenPort = 51820
[Peer]
PublicKey = $(cat "$tmp/keys/client.pub")
PresharedKey = $(cat "$tmp/keys/psk")
AllowedIPs = 10.77.0.2/32, fd13::2/128
END
cat > "$tmp/$edge.conf" <<END
[Interface]
PrivateKey = $(cat "$tmp/keys/client")
Address = 10.77.0.2/32, fd13::2/128
DNS = 10.77.0.1, engarde.test
MTU = 1350
SaveConfig = true
PostUp = touch $tmp/%i-up
PostDown = touch $tmp/%i-down
[Peer]
PublicKey = $(cat "$tmp/keys/server.pub")
PresharedKey = $(cat "$tmp/keys/psk")
AllowedIPs = 0.0.0.0/0, ::/0
Endpoint = 198.18.21.1:51820
PersistentKeepalive = 15
END
ip -4 rule add pref 31234 table main suppress_prefixlength 0
if [ "${DISCOVERY:-0}" = 1 ]; then
	# Simulate migration from a WG profile pointing at the old local relay.
	sed -i 's/^Endpoint = .*/Endpoint = 127.0.0.1:59401/' "$tmp/$edge.conf"
	sed -i 's/^ListenPort = .*/ListenPort = 51819/' "$tmp/$hub.conf"
	cat > "$tmp/$edge.yml" <<YAML
client:
  description: Test discovered uplinks
  listenAddr: "127.0.0.1:59401"
  dstAddr: "198.18.21.1:51820"
  excludedInterfaces: ["eth0"]
  interfaceLabels: {"$b": "Backup"}
  dstOverrides:
    - ifName: "$b"
      dstAddr: "198.18.22.1:51820"
  webManager:
    listenAddr: "127.0.0.1:19382"
    username: lab
    password: lab
YAML
	cat > "$tmp/$hub.yml" <<YAML
server:
  listenAddr: "0.0.0.0:51820"
  clientTimeout: 4
  webManager:
    listenAddr: "127.0.0.1:19383"
YAML
fi
hub_run wg-engarde up "$tmp/$hub.conf"
if [ "${DISCOVERY:-0}" = 1 ]; then
	test "$(hub_run wg show "$hub" listen-port)" = 51820
	wg-engarde up "$tmp/$edge.conf"
	"$PROBE" wait "$a" active
	# A validated uplink can precede the first authenticated WireGuard handshake.
	for attempt in 1 2 3 4 5; do
		ping -c 1 -W 2 10.77.0.1 && break
		[ "$attempt" -lt 5 ] || exit 1
	done
	wg show "$edge" latest-handshakes | awk '$2 > 0 { ready=1 } END { exit !ready }'
	before=$(wg show "$edge" latest-handshakes)
	add_line "$b" "$br" 22
	"$PROBE" wait "$b" active
	hub_run "$PROBE" server 198.18.22.2
	"$PROBE" exclude "$b"
	"$PROBE" wait "$b" excluded
	hub_run "$PROBE" absent 198.18.22.2
	"$PROBE" include "$b"
	"$PROBE" wait "$b" active
	"$PROBE" swap-exclusion "$b"
	"$PROBE" wait "$b" excluded
	"$PROBE" reset-exclusions "$b"
	"$PROBE" wait "$b" active
	ip addr del 198.18.22.2/24 dev "$b"
	ip addr add 198.18.22.9/24 dev "$b"
	hub_run "$PROBE" server 198.18.22.9
	hub_run "$PROBE" absent 198.18.22.2
	test "$before" = "$(wg show "$edge" latest-handshakes)"
else
	wg-engarde up --extra-path 198.18.22.1:51820 "$tmp/$edge.conf"
fi
test -e "$tmp/$edge-up"
wg-engarde status "$tmp/$edge.conf" > "$tmp/status"
grep -q 'MTU: 1350' "$tmp/status"
for key in client psk; do
	if grep -Fq "$(cat "$tmp/keys/$key")" "$tmp/status"; then exit 1; fi
done
if wg-engarde up "$tmp/$edge.conf"; then exit 1; fi
table=$(wg show "$edge" fwmark);table=$((table))
ip -4 route show table "$table" | grep -q "default dev $edge"
ip -6 route show table "$table" | grep -q "default dev $edge"
if [ -f /etc/openwrt_release ]; then
	for delay in 1 2 3 4 5; do
		grep -q 'nameserver 10.77.0.1' /tmp/resolv.conf.d/resolv.conf.auto && break
		sleep 1
	done
	grep -q 'nameserver 10.77.0.1' /tmp/resolv.conf.d/resolv.conf.auto
	grep -q 'engarde.test' /tmp/resolv.conf.d/resolv.conf.auto
else
	resolvconf -l | grep -q 'nameserver 10.77.0.1'
fi
ping -c 3 -W 2 10.77.0.1
ping6 -c 2 -W 2 fd13::1
ip link set "$a" down
ping -c 3 -W 2 10.77.0.1
if [ -f /etc/openwrt_release ]; then
	# fw4 rejects unsolicited input on unassigned interfaces. Grant only the
	# lab peer ICMP access for the reverse probe, like an operator's zone rule.
	nft insert rule inet fw4 input iifname "$edge" ip saddr 10.77.0.1 icmp type echo-request accept comment "\"eg-test-$tag\""
fi
hub_run ping -c 2 -W 2 10.77.0.2
ip link set "$a" up
wg-engarde down "$tmp/$edge.conf"
test -e "$tmp/$edge-down"
test ! -e "/sys/class/net/$edge"
if ip -4 rule show | grep -q "lookup $table"; then exit 1; fi
if ip -6 rule show | grep -q "lookup $table"; then exit 1; fi
ip -4 rule show | grep -q "^31234:.*suppress_prefixlength 0"
grep -Eq '^Address = 10\.77\.0\.2/32' "$tmp/$edge.conf"
if [ "${DISCOVERY:-0}" = 1 ]; then
	grep -q '^Endpoint = 127.0.0.1:59401$' "$tmp/$edge.conf"
fi
grep -q '^DNS = 10.77.0.1' "$tmp/$edge.conf"
if [ -f /etc/openwrt_release ]; then
	if grep -q 'nameserver 10.77.0.1' /tmp/resolv.conf.d/resolv.conf.auto; then exit 1; fi
fi
# Check the failure path after addresses and routes have already been applied.
sed -i 's/^SaveConfig = true/SaveConfig = false/; s/^PostUp = .*/PostUp = false/' "$tmp/$edge.conf"
if wg-engarde up "$tmp/$edge.conf"; then echo 'PostUp failure was hidden' >&2; exit 1; fi
for wait in 1 2 3 4 5; do [ ! -e "/sys/class/net/$edge" ] && break; sleep 1; done
test ! -e "/sys/class/net/$edge"
if ip -4 rule show | grep -q "lookup $table"; then exit 1; fi

# AllowedIPs still configure WireGuard when OS routes are explicitly disabled.
sed -i -e '/^PostUp = /d' -e '/^DNS = /d' -e 's/^SaveConfig = false/Table = off/' "$tmp/$edge.conf"
wg-engarde up "$tmp/$edge.conf"
if ip -4 rule show | grep -q "lookup $table"; then exit 1; fi
if ip -6 rule show | grep -q "lookup $table"; then exit 1; fi
wg-engarde down "$tmp/$edge.conf"
hub_run wg-engarde down "$tmp/$hub.conf"
echo "PASS managed profile, IPv4/IPv6, full tunnel, DNS, MTU, PSK, keepalive, replica, status, hooks, save, rollback, Table=off"
