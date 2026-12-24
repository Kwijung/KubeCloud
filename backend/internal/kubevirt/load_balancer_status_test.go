package kubevirt

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func TestParseLoadBalancerState(t *testing.T) {
	got := parseLoadBalancerState(strings.Join([]string{
		"KLB 80/vm-a UP", "KLB 80/vm-b DOWN", "KLB 443/vm-a UP", "KLB 80/vm-c no check", "KLB 80/vm-e INI",
		"[WARNING]  (12) : Server l80-8080/vm-a is DOWN",
		"reloaded",
		"KLB 80/vm-a DOWN 1/2", "KLB 80/vm-b UP 2/3", // after the reload
		"KLB 80/vm-d", "KLB", "KLB 443/vm-", // the last line is cut off
	}, "\n"))
	want := map[string]string{"80/vm-a": "unhealthy", "80/vm-b": "healthy", "443/vm-a": "healthy", "80/vm-c": "unknown", "80/vm-e": "unknown"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestLoadBalancerState(t *testing.T) {
	pod := func(name string, ready corev1.ConditionStatus) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.PodStatus{
			Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}}}}
	}
	going := pod("going", corev1.ConditionTrue)
	going.DeletionTimestamp = ptr(metav1.Now())
	var pods []corev1.Pod
	logStatus := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch q := r.URL.Query(); r.URL.Path {
		case "/api/v1/namespaces/fjord-vms/pods":
			if q.Get("labelSelector") != "fjord-cloud.io/load-balancer-id=lb-1" {
				t.Errorf("listed %s", r.URL)
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: pods})
		case "/api/v1/namespaces/fjord-vms/pods/lb/log":
			// Old lines would show a target that was taken out of the config as it last was.
			if q.Get("container") != "haproxy" || q.Get("sinceSeconds") != "20" || q.Get("tailLines") != "204" {
				t.Errorf("read %s", r.URL)
			}
			w.WriteHeader(logStatus)
			fmt.Fprint(w, "KLB 80/data-vm-a UP\nKLB 80/not-a-target UP\n")
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	defer server.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	reader := NewStatusReader("fjord-vms", "", nil)
	reader.pods = client
	lb := testLoadBalancer()
	lb.Listeners[0].Targets = append(lb.Listeners[0].Targets, domain.LoadBalancerTarget{VMID: "data-vm-off"})

	unknown := map[string]string{"80/data-vm-a": "unknown", "80/data-vm-off": "unknown"}
	check := func(what string, wantReady bool, want map[string]string, wantErr bool) {
		t.Helper()
		ready, targets, err := reader.LoadBalancerState(context.Background(), lb)
		if ready != wantReady || !reflect.DeepEqual(targets, want) || (err != nil) != wantErr {
			t.Errorf("%s: %v %v %v", what, ready, targets, err)
		}
	}
	check("no pod", false, unknown, false)
	pods = []corev1.Pod{going, pod("lb", corev1.ConditionFalse)}
	check("starting", false, unknown, false)
	pods = []corev1.Pod{going, pod("lb", corev1.ConditionTrue)}
	check("running", true, map[string]string{"80/data-vm-a": "healthy", "80/data-vm-off": "unknown"}, false)
	logStatus = http.StatusInternalServerError
	check("log cannot be read", true, unknown, true)
}
