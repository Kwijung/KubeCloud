#!/usr/bin/env bash
# Prints the external network manifest for kube-ovn NAT gateways and floating IPs, and the API setting that goes
# with it. Run it on a node: the NIC, network and gateway default to the node's own.
#
#   ./external-network.sh --floating-ips 10.0.1.210-10.0.1.219 --gateways 10.0.1.200-10.0.1.209 | kubectl apply -f -
#
# --floating-ips  addresses given to users, "first-last"; leave it out for no floating IPs
# --gateways      addresses for the NAT gateways themselves, "first-last"
# --interface, --cidr, --gateway  another network than the node's, such as a VLAN interface eth0.100
#
# Nothing else on the network may use either range. The script cannot check that, so both are for you to choose.
set -euo pipefail

fail() { echo "external-network.sh: $*" >&2; exit 1; }

floating= gateways= interface= cidr= gateway=
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || fail "$1 needs a value"
  case "$1" in
    --floating-ips) floating=$2 ;;
    --gateways) gateways=$2 ;;
    --interface) interface=$2 ;;
    --cidr) cidr=$2 ;;
    --gateway) gateway=$2 ;;
    *) fail "unknown option $1" ;;
  esac
  shift 2
done
[ -n "$gateways" ] || fail "--gateways is required"

if [ -z "$interface" ] || [ -z "$cidr" ] || [ -z "$gateway" ]; then
  command -v ip >/dev/null || fail "no ip command here; give --interface, --cidr and --gateway"
fi
if [ -z "$interface" ]; then
  interface=$(ip -4 route show default | awk '{for (i = 1; i < NF; i++) if ($i == "dev") {print $(i + 1); exit}}')
  [ -n "$interface" ] || fail "no default route; give --interface"
fi
if [ -z "$cidr" ]; then
  cidr=$(ip -4 route show dev "$interface" proto kernel scope link | awk '$1 ~ "/" {print $1; exit}')
  [ -n "$cidr" ] || fail "$interface has no network; give --cidr"
fi
if [ -z "$gateway" ]; then
  gateway=$(ip -4 route show default dev "$interface" | awk '{for (i = 1; i < NF; i++) if ($i == "via") {print $(i + 1); exit}}')
  [ -n "$gateway" ] || fail "$interface has no default gateway; give --gateway"
fi

number() {
  local a b c d extra
  IFS=. read -r a b c d extra <<<"$1"
  for part in "$a" "$b" "$c" "$d"; do
    [[ $part =~ ^[0-9]{1,3}$ ]] && [ "$((10#$part))" -le 255 ] || fail "$1 is not an ipv4 address"
  done
  [ -z "$extra" ] || fail "$1 is not an ipv4 address"
  echo $(((10#$a << 24) + (10#$b << 16) + (10#$c << 8) + 10#$d))
}
address() { echo "$(($1 >> 24 & 255)).$(($1 >> 16 & 255)).$(($1 >> 8 & 255)).$(($1 & 255))"; }

bits=${cidr#*/}
[[ $cidr == */* && $bits =~ ^[0-9]+$ ]] && [ "$bits" -ge 8 ] && [ "$bits" -le 30 ] || fail "$cidr is not an ipv4 cidr between /8 and /30"
base=$(number "${cidr%/*}")
size=$((1 << (32 - bits)))
base=$((base / size * size))
first=$((base + 1)) last=$((base + size - 2))
router=$(number "$gateway")
[ "$router" -ge "$first" ] && [ "$router" -le "$last" ] || fail "gateway $gateway is outside $cidr"

# Sets lo and hi from "first-last", which must be host addresses of the network without its gateway.
range() {
  lo=$(number "${1%-*}") hi=$(number "${1#*-}")
  [ "$lo" -le "$hi" ] || fail "$1 is backwards"
  [ "$lo" -ge "$first" ] && [ "$hi" -le "$last" ] || fail "$1 is outside $cidr"
  [ "$router" -lt "$lo" ] || [ "$router" -gt "$hi" ] || fail "$1 contains the gateway $gateway"
}
if [ -n "$floating" ]; then
  range "$floating"
  floating_lo=$lo floating_hi=$hi
fi
range "$gateways"
if [ -n "$floating" ] && [ "$floating_lo" -le "$hi" ] && [ "$lo" -le "$floating_hi" ]; then
  fail "--floating-ips and --gateways overlap"
fi

# kube-ovn may hand out only the gateway addresses by itself. Floating IPs are excluded too: Fjord Cloud asks for
# each by address.
exclude=
[ "$lo" -eq "$first" ] || exclude+="    - $(address "$first")..$(address $((lo - 1)))"$'\n'
[ "$hi" -eq "$last" ] || exclude+="    - $(address $((hi + 1)))..$(address "$last")"$'\n'

cat <<YAML
apiVersion: k8s.cni.cncf.io/v1
kind: NetworkAttachmentDefinition
metadata:
  name: ovn-vpc-external-network
  namespace: kube-system
spec:
  config: '{"cniVersion":"0.3.0","type":"macvlan","master":"$interface","mode":"bridge","ipam":{"type":"kube-ovn","server_socket":"/run/openvswitch/kube-ovn-daemon.sock","provider":"ovn-vpc-external-network.kube-system"}}'
---
apiVersion: kubeovn.io/v1
kind: Subnet
metadata:
  name: ovn-vpc-external-network
spec:
  protocol: IPv4
  provider: ovn-vpc-external-network.kube-system
  cidrBlock: $(address "$base")/$bits
  gateway: $gateway
YAML
[ -z "$exclude" ] || printf '  excludeIps:\n%s' "$exclude"
{
  echo "external network: $interface, $(address "$base")/$bits, gateway $gateway"
  echo "set on the API: FJORD_FLOATING_IP_RANGE=$floating"
} >&2
