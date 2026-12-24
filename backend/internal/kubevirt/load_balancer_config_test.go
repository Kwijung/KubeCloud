package kubevirt

import (
	"strings"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func TestLoadBalancerConfigAlgorithms(t *testing.T) {
	for algorithm, balance := range map[string]string{
		domain.AlgorithmRoundRobin: "roundrobin", domain.AlgorithmLeastConnections: "leastconn", domain.AlgorithmSourceIP: "source",
	} {
		lb := testLoadBalancer()
		lb.Listeners[0].Algorithm = algorithm
		want := "\nlisten l80-8080\n  bind 10.0.0.252:80\n  balance " + balance + "\n  server data-vm-a 10.0.0.5:8080 check inter 5s fall 3 rise 2 init-state down tcp-ut 1m\n"
		if got := BuildLoadBalancerConfig(lb); !strings.HasSuffix(got, want) {
			t.Errorf("%s:\n%s\nwant the end to be%s", algorithm, got, want)
		}
	}
}

func TestLoadBalancerConfigWithoutTargets(t *testing.T) {
	lb := testLoadBalancer()
	lb.Listeners[0].Targets = nil
	lb.Listeners = append(lb.Listeners, domain.LoadBalancerListener{Port: 443, TargetPort: 8443, Algorithm: domain.AlgorithmRoundRobin,
		Targets: []domain.LoadBalancerTarget{{VMID: "data-vm-off"}}}) // a VM that is off has no address
	got := BuildLoadBalancerConfig(lb)
	if strings.Contains(got, "server data") || !strings.HasSuffix(got, "\nlisten l80-8080\n  bind 10.0.0.252:80\n  balance roundrobin\n\nlisten l443-8443\n  bind 10.0.0.252:443\n  balance roundrobin\n") {
		t.Errorf("config\n%s", got)
	}
}

// The reload loop needs the state of the old process, and every connection logged would push the target
// states out of the lines the API reads.
func TestLoadBalancerConfigGlobals(t *testing.T) {
	got := BuildLoadBalancerConfig(testLoadBalancer())
	for _, line := range []string{
		"maxconn 2000", "nbthread 4", "mworker-max-reloads 4", "tune.notsent-lowat.client 16384", "tune.notsent-lowat.server 16384",
		"tune.rcvbuf.client 32768", "tune.rcvbuf.server 16384",
		"timeout tunnel 1h", "timeout client-fin 1m", "timeout server-fin 1m", "option clitcpka", "option srvtcpka", "srvtcpka-idle 20s", "srvtcpka-intvl 10s", "max-spread-checks 100",
		"stats socket ipv4@127.0.0.1:9999 level user", "server-state-file /tmp/server-state", "load-server-state-from-file global",
	} {
		if !strings.Contains(got, "\n  "+line+"\n") {
			t.Errorf("no line %q in\n%s", line, got)
		}
	}
	if strings.Contains(got, "log") {
		t.Errorf("connections are logged:\n%s", got)
	}
}

func TestLoadBalancerConfigTakesNoForeignText(t *testing.T) {
	lb := testLoadBalancer()
	clean := BuildLoadBalancerConfig(lb)
	lb.Name = "web\n  bind :9"
	lb.Listeners[0].AllowedCIDRs = []string{"0.0.0.0/0\nlisten x"}
	lb.Listeners[0].Targets[0].VMName = "vm\n  server x 1.2.3.4:1"
	lb.Listeners[0].Targets = append(lb.Listeners[0].Targets,
		domain.LoadBalancerTarget{VMID: "vm\n  server x 1.2.3.4:1", PrivateIP: "10.0.0.6"},
		domain.LoadBalancerTarget{VMID: "$(id)", PrivateIP: "10.0.0.6"},
		domain.LoadBalancerTarget{VMID: "data-vm-b", PrivateIP: "10.0.0.6\n  server x 1.2.3.4:1"},
		domain.LoadBalancerTarget{VMID: "data-vm-g", PrivateIP: lb.PrivateIP}, // would connect to itself without end
		// The guest agent reports a VM's address. These would lead to the pod itself or its neighbors.
		domain.LoadBalancerTarget{VMID: "data-vm-c", PrivateIP: "127.0.0.1"},
		domain.LoadBalancerTarget{VMID: "data-vm-d", PrivateIP: "0.0.0.0"},
		domain.LoadBalancerTarget{VMID: "data-vm-e", PrivateIP: "169.254.169.254"},
		domain.LoadBalancerTarget{VMID: "data-vm-f", PrivateIP: "fe80::1%eth0"},
	)
	if got := BuildLoadBalancerConfig(lb); got != clean {
		t.Errorf("got\n%s\nwant\n%s", got, clean)
	}
}
