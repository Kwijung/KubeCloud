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
// process's target states from the state file: without them it would take a dead target for a live one.
// After a reload the old process stays until its last connection ends, so two limits keep the pod within its
// memory: maxconn, without which HAProxy makes room for every file it may open (measured 47 MB a process, 15 MB
// with it), and mworker-max-reloads, which ends a process, with its connections, that is older than 4 reloads.
// Connections are not logged: the API reads the target states from the last lines of the pod's log.
const loadBalancerConfigHeader = `global
  maxconn 10000
  mworker-max-reloads 4
  stats socket ipv4@127.0.0.1:9999 level user
  server-state-file /tmp/server-state

defaults
  mode tcp
  timeout connect 5s
  timeout client 1m
  timeout server 1m
  load-server-state-from-file global
`

// loadBalancerScript runs HAProxy, reloads it when the mounted config changes, and prints every target's state
// every 5 seconds as "KLB <port>/<vm id> <state>". A config HAProxy refuses is tried once and the running one
// kept. A stop comes as USR1, the HAProxy image's stop signal, or as TERM. The state query prints servers only (type 4), with their status in column 18.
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
      query "show servers state" > /tmp/server-state
      cp /tmp/seen.cfg /tmp/live.cfg
      kill -USR2 $pid
      echo "config reloaded"
    else
      echo "config refused, keeping the last one"
    fi
  fi
  if [ $((tick % 5)) = 0 ]; then
    query "show stat -1 4 -1" | awk -F, '/^l[0-9]/ { split(substr($1, 2), port, "-"); print "KLB " port[1] "/" $2 " " $18 }'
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
			if err != nil || !addr.Is4() || !addr.IsGlobalUnicast() || !haproxyServerName.MatchString(t.VMID) {
				continue
			}
			fmt.Fprintf(&b, "  server %s %s:%d check inter 5s fall 3 rise 2\n", t.VMID, addr, l.TargetPort)
		}
	}
	return b.String()
}
