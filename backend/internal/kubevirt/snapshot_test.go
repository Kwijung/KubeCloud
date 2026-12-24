package kubevirt

import (
	"context"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

var snapshotGVR = schema.GroupVersionResource{Group: "snapshot.storage.k8s.io", Version: "v1", Resource: "volumesnapshots"}

func testSnapshot() domain.Snapshot {
	return domain.Snapshot{ID: "platform-snap-01-abc123", ProjectID: "platform", Name: "snap-01", VolumeID: "platform-data-01-def456", SizeBytes: 1 << 30}
}

func TestBuildVolumeSnapshot(t *testing.T) {
	s := testSnapshot()
	obj := BuildVolumeSnapshot("kloudia-vms", "csi-nfs-snapclass", s)
	if obj["apiVersion"] != "snapshot.storage.k8s.io/v1" || obj["kind"] != "VolumeSnapshot" {
		t.Fatalf("kind %v %v", obj["apiVersion"], obj["kind"])
	}
	meta := obj["metadata"].(map[string]any)
	if meta["name"] != "platform-snap-01-abc123-snapshot" || meta["namespace"] != "kloudia-vms" {
		t.Fatalf("metadata %#v", meta)
	}
	labels := meta["labels"].(map[string]any)
	if labels["kloudia.io/snapshot"] != volumeHash(s.ID) || labels["kloudia.io/project"] != "platform" || len(labels["kloudia.io/snapshot"].(string)) != 12 {
		t.Fatalf("labels %#v", labels)
	}
	if meta["annotations"].(map[string]any)["kloudia.io/snapshot-id"] != s.ID {
		t.Fatalf("annotations %#v", meta["annotations"])
	}
	spec := obj["spec"].(map[string]any)
	if spec["volumeSnapshotClassName"] != "csi-nfs-snapclass" {
		t.Fatalf("class %#v", spec)
	}
	if spec["source"].(map[string]any)["persistentVolumeClaimName"] != "platform-data-01-def456-volume" {
		t.Fatalf("source %#v", spec["source"])
	}
	// No class configured: the field is left out so the cluster's default class is used.
	if _, ok := BuildVolumeSnapshot("kloudia-vms", "", s)["spec"].(map[string]any)["volumeSnapshotClassName"]; ok {
		t.Fatal("empty class should leave volumeSnapshotClassName out")
	}
}

func TestBuildVolumeDataVolumeFromSnapshot(t *testing.T) {
	v := domain.Volume{ID: "platform-restored-111111", ProjectID: "platform", SizeBytes: 1 << 30, SourceSnapshotID: "platform-snap-01-abc123"}
	dv := BuildVolumeDataVolume("kloudia-vms", "kvirt", "", v)
	source := dv["spec"].(map[string]any)["source"].(map[string]any)
	snap, ok := source["snapshot"].(map[string]any)
	if !ok || len(source) != 1 || snap["namespace"] != "kloudia-vms" || snap["name"] != "platform-snap-01-abc123-snapshot" {
		t.Fatalf("source %#v", source)
	}
	if got := dv["spec"].(map[string]any)["storage"].(map[string]any)["resources"].(map[string]any)["requests"].(map[string]any)["storage"]; got != "1Gi" {
		t.Fatalf("size %v", got)
	}
}

func TestProvisionerSnapshotLifecycle(t *testing.T) {
	applier := &recordingApplier{}
	p := NewProvisioner("kloudia-vms", "kvirt", applier)
	p.SetSnapshotClass("csi-nfs-snapclass")
	s := testSnapshot()
	if err := p.CreateSnapshot(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if len(applier.resources) != 1 || applier.resources[0]["kind"] != "VolumeSnapshot" ||
		applier.resources[0]["spec"].(map[string]any)["volumeSnapshotClassName"] != "csi-nfs-snapclass" {
		t.Fatalf("applied %#v", applier.resources)
	}
	if err := p.DeleteSnapshot(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if len(applier.deletedResources) != 1 || applier.deletedResources[0]["kind"] != "VolumeSnapshot" {
		t.Fatalf("deleted %#v", applier.deletedResources)
	}
}

func TestDynamicApplierKnowsVolumeSnapshots(t *testing.T) {
	gvr, namespaced, err := resourceMapping(BuildVolumeSnapshot("kloudia-vms", "", testSnapshot()))
	if err != nil || gvr != snapshotGVR || !namespaced {
		t.Fatalf("got %v %v %v", gvr, namespaced, err)
	}
}

func snapshotObject(s domain.Snapshot, status map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: BuildVolumeSnapshot("kloudia-vms", "", s)}
	if status != nil {
		obj.Object["status"] = status
	}
	return obj
}

func TestSnapshotStateTable(t *testing.T) {
	s := testSnapshot()
	cases := []struct {
		name   string
		obj    *unstructured.Unstructured
		status string
		msg    string
		stored int64
	}{
		{"missing", nil, SnapshotMissing, "", 0},
		{"no status yet", snapshotObject(s, nil), SnapshotCreating, "", 0},
		{"copying", snapshotObject(s, map[string]any{"readyToUse": false}), SnapshotCreating, "", 0},
		{"ready", snapshotObject(s, map[string]any{"readyToUse": true, "restoreSize": "1083514641"}), SnapshotReady, "", 1083514641},
		{"ready, size in units", snapshotObject(s, map[string]any{"readyToUse": true, "restoreSize": "1Gi"}), SnapshotReady, "", 1 << 30},
		{"failed", snapshotObject(s, map[string]any{"readyToUse": false, "error": map[string]any{"message": "tar failed"}}), SnapshotFailed, "tar failed", 0},
	}
	for _, tc := range cases {
		got := snapshotState(tc.obj)
		if got.Status != tc.status || got.Message != tc.msg || got.StoredBytes != tc.stored {
			t.Errorf("%s: got %+v", tc.name, got)
		}
	}
}

func TestSnapshotStatesListsOnce(t *testing.T) {
	a, b := testSnapshot(), testSnapshot()
	b.ID = "platform-snap-02-fff000"
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		snapshotGVR: "VolumeSnapshotList",
	}, snapshotObject(a, map[string]any{"readyToUse": true, "restoreSize": "100"}))
	r := NewStatusReader("kloudia-vms", "kvirt", client)
	states, err := r.SnapshotStates(context.Background(), []domain.Snapshot{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if states[a.ID].Status != SnapshotReady || states[a.ID].StoredBytes != 100 || states[b.ID].Status != SnapshotMissing {
		t.Fatalf("states %+v", states)
	}
	lists := 0
	for _, action := range client.Actions() {
		if action.GetVerb() == "list" {
			lists++
			if sel := action.(k8stesting.ListAction).GetListRestrictions().Labels.String(); !strings.Contains(sel, "kloudia.io/snapshot") {
				t.Fatalf("selector %q", sel)
			}
		}
	}
	if lists != 1 {
		t.Fatalf("expected one list, got %d", lists)
	}
}

func vmObject(name, runStrategy string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachine",
		"metadata": map[string]any{"name": name, "namespace": "kloudia-vms"},
		"spec":     map[string]any{"runStrategy": runStrategy},
	}}
}

func TestVirtualMachineHalted(t *testing.T) {
	cases := []struct {
		name    string
		objects []runtime.Object
		want    bool
	}{
		{"halted, no VMI", []runtime.Object{vmObject("vm-a", "Halted")}, true},
		{"always, VMI gone for a moment", []runtime.Object{vmObject("vm-a", "Always")}, false},
		{"halted but still shutting down", []runtime.Object{vmObject("vm-a", "Halted"), vmiObject("vm-a", nil)}, false},
		{"running", []runtime.Object{vmObject("vm-a", "Always"), vmiObject("vm-a", nil)}, false},
		{"not in the cluster", nil, true},
	}
	for _, tc := range cases {
		client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), tc.objects...)
		got, err := NewStatusReader("kloudia-vms", "kvirt", client).VirtualMachineHalted(context.Background(), "vm-a")
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestSnapshotsSupported(t *testing.T) {
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{snapshotGVR: "VolumeSnapshotList"})
	if ok, err := NewStatusReader("kloudia-vms", "kvirt", client).SnapshotsSupported(context.Background()); err != nil || !ok {
		t.Fatalf("installed: %v %v", ok, err)
	}
	client = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{snapshotGVR: "VolumeSnapshotList"})
	client.PrependReactor("list", "volumesnapshots", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(snapshotGVR.GroupResource(), "")
	})
	if ok, err := NewStatusReader("kloudia-vms", "kvirt", client).SnapshotsSupported(context.Background()); err != nil || ok {
		t.Fatalf("not installed: %v %v", ok, err)
	}
}
