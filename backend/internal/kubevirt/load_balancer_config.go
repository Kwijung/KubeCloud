package kubevirt

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

// loadBalancerConfigHeader is the part every load balancer shares. The stats socket is on TCP because the
// image has no tool for a unix socket, and at the lowest level, which can only read. A reload reads the old
// process's target states from the state file: without them every target would start as not checked yet.
// Connections are not logged: the API reads the target states from the last lines of the pod's log.
//
// The numbers belong together with the pod's memory limit of 512Mi. A connection whose receiver has stopped
// reading fills kernel socket buffers, which count toward it. Measured with 1000 connections: 106 KB for a
// download, 141 KB for an upload, 229 KB when both ways stall, and 18 MB for HAProxy itself. That makes an
// estimated 225, 293 and 465 MB for maxconn of them. Downloads are held down by notsent-lowat, which leaves a fast
// one its window. Uploads have only the receive buffer for that, which limits one connection to about 1.2 MB/s at a
// round trip of 30 ms. Each thread takes memory too, and HAProxy would start one for every core of the node.
//
// An idle connection may stay for an hour, with keepalives to find peers that are gone. On the target's side
// tcp-ut below ends a connection a minute after its last answer, so several probes have to fit in that. A
// connection one side has closed gets a minute: the other side may be a hung server.
const loadBalancerConfigHeader = `global
  maxconn 2000
  nbthread 4
  mworker-max-reloads 4
  max-spread-checks 100
  tune.notsent-lowat.client 16384
  tune.notsent-lowat.server 16384
  tune.rcvbuf.client 32768
  tune.rcvbuf.server 16384
  stats socket ipv4@127.0.0.1:9999 level user
  server-state-file /tmp/server-state

defaults
  mode tcp
  timeout connect 5s
  timeout client 1m
  timeout server 1m
  timeout tunnel 1h
  timeout client-fin 1m
  timeout server-fin 1m
  option clitcpka
  option srvtcpka
  clitcpka-idle 2m
  srvtcpka-idle 20s
  srvtcpka-intvl 10s
  load-server-state-from-file global
`

// loadBalancerScript runs HAProxy, reloads it when the mounted config changes, and prints every target's state
// every 5 seconds as "KLB <port>/<vm id> <state>". A config HAProxy refuses is tried once and the running one
// kept. A stop comes as USR1, the HAProxy image's stop signal, or as TERM.
//
// Old processes keep their connections after a reload, unless more than 200 MB is in use: then they are closed, as
// 200 MB, 15 MB for the new process and an estimated 275 MB for 2000 stalled uploads just fit in 512 MB. This does
// not cover 2000 new connections stalled both ways, nor kept connections that stall later. Not knowing the use
// counts as too much.
//
// The state query prints servers only (type 4): their status is in column 18, and column 37 has INI until the
// first check.
const loadBalancerScript = `query() { echo "$1" | nc -w 2 127.0.0.1 9999; }
cp /cfg/haproxy.cfg /tmp/seen.cfg
cp /tmp/seen.cfg /tmp/live.cfg
: > /tmp/server-state
haproxy -W -db -f /tmp/live.cfg & pid=$!
trap 'kill -TERM $pid; wait $pid; exit 0' TERM USR1
tick=0
while kill -0 $pid 2>/dev/null; do
  if ! cmp -s /cfg/haproxy.cfg /tmp/seen.cfg; then
    cp /cfg/haproxy.cfg /tmp/seen.cfg
    if haproxy -c -q -f /tmp/seen.cfg; then
      query "show servers state" > /tmp/server-state.new
      if [ -s /tmp/server-state.new ]; then mv /tmp/server-state.new /tmp/server-state; fi
      cp /tmp/seen.cfg /tmp/live.cfg
      used=$(cat /sys/fs/cgroup/memory.current)
      if [ "${used:-999999999}" -gt 209715200 ]; then
        sed -i 's/^  mworker-max-reloads .*/  mworker-max-reloads 0/' /tmp/live.cfg
        echo "memory in use: ${used:-unknown}, closing the connections of old processes"
      fi
      kill -USR2 $pid
      echo "reload requested"
    else
      echo "config refused, keeping the last one"
    fi
  fi
  if [ $((tick % 5)) = 0 ]; then
    query "show stat -1 4 -1" | awk -F, '/^l[0-9]/ { split(substr($1, 2), port, "-"); print "KLB " port[1] "/" $2 " " ($37 ~ /INI/ ? "INI" : $18) }'
  fi
  tick=$((tick + 1))
  sleep 1
done
exit 1
`

var haproxyAlgorithms = map[string]string{
	domain.AlgorithmRoundRobin:       "roundrobin",
	domain.AlgorithmLeastConnections: "leastconn",
	domain.AlgorithmSourceIP:         "source",
}

// haproxyServerName is what a VM ID looks like. Nothing else may get into the config as a server's name.
var haproxyServerName = regexp.MustCompile(`^[a-z0-9-]+$`)

// BuildLoadBalancerConfig builds the HAProxy config of a load balancer, leaving out targets without an address.
// It holds only parsed addresses, numbers and VM IDs, never text a user wrote.
func BuildLoadBalancerConfig(lb domain.LoadBalancer) string {
	var b strings.Builder
	b.WriteString(loadBalancerConfigHeader)
	for _, l := range lb.Listeners {
		// The target port is in the name so that changing it starts with fresh states: HAProxy finds a server's
		// saved state by name, and takes the port from there over the one in the config.
		fmt.Fprintf(&b, "\nlisten l%d-%d\n  bind %s:%d\n  balance %s\n", l.Port, l.TargetPort, lb.PrivateIP, l.Port, haproxyAlgorithms[l.Algorithm])
		for _, t := range l.Targets {
			// A VM's address can come from its guest agent, so it must not lead back into the pod.
			addr, err := netip.ParseAddr(t.PrivateIP)
			if err != nil || t.PrivateIP == lb.PrivateIP || !addr.Is4() || !addr.IsGlobalUnicast() || !haproxyServerName.MatchString(t.VMID) {
				continue
			}
			// It starts down until a first check succeeds. tcp-ut ends a connection whose target has taken no data
			// for a minute: HAProxy does not notice when the client of such a connection leaves.
			fmt.Fprintf(&b, "  server %s %s:%d check inter 5s fall 3 rise 2 init-state down tcp-ut 1m\n", t.VMID, addr, l.TargetPort)
		}
	}
	return b.String()
}
