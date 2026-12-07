#!/usr/bin/env bash
# Run as root on a disposable macOS host with Bash 4+, wg and wg-engarde on PATH.
set -euo pipefail
[[ $(uname -s) == Darwin && $EUID == 0 ]]
umask 077
dir=$(mktemp -d)
name="egtest$$"
profile="$dir/$name.conf"
up=0
cleanup() {
	if (( up )); then wg-engarde down "$profile"; fi
	rm -rf "$dir"
}
trap cleanup EXIT
cat >"$profile" <<PROFILE
[Interface]
PrivateKey = $(wg genkey)
Address = 198.18.51.1/32, fd13:51::1/128
MTU = 1350
PostUp = touch $dir/up
PostDown = touch $dir/down
[Peer]
PublicKey = $(wg genkey | wg pubkey)
AllowedIPs = 198.18.51.2/32, fd13:51::2/128
PROFILE
wg-engarde up "$profile"
up=1
device=$(cat "/var/run/wireguard/$name.name")
[[ $device == utun* && -e $dir/up ]]
wg-engarde status "$profile" | grep 'MTU: 1350'
ifconfig "$device" | grep '198.18.51.1'
ifconfig "$device" | grep 'fd13:51::1'
route -n get -inet 198.18.51.2 | grep -Eq "interface: $device$"
route -n get -inet6 fd13:51::2 | grep -Eq "interface: $device$"
wg-engarde down "$profile"
up=0
[[ -e $dir/down ]]
if ifconfig "$device" >/dev/null 2>&1; then exit 1; fi
echo 'PASS macOS managed split tunnel'
