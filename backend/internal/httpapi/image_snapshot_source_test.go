package httpapi

import (
	"context"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/kubevirt"
)

func TestImageSnapshotSourceReadsTheSnapshotsState(t *testing.T) {
	store := &fakeCatalogStore{snapshots: []domain.Snapshot{
		{ID: "s-ready", ProjectID: "platform", Name: "a"},
		{ID: "s-making", ProjectID: "platform", Name: "b"},
		{ID: "s-failed", ProjectID: "platform", Name: "c"},
		{ID: "s-missing", ProjectID: "platform", Name: "d"},
	}}
	reader := &fakeSnapshotReader{states: map[string]kubevirt.SnapshotState{
		"s-ready":   {Status: kubevirt.SnapshotReady},
		"s-failed":  {Status: kubevirt.SnapshotFailed},
		"s-missing": {Status: kubevirt.SnapshotMissing},
	}}
	source := NewImageSnapshotSource(store, reader)
	check := func(id string, exists, ready, failed bool) {
		t.Helper()
		e, r, f, err := source.SnapshotState(context.Background(), "platform", id)
		if err != nil || e != exists || r != ready || f != failed {
			t.Fatalf("%s: %v %v %v %v", id, e, r, f, err)
		}
	}
	check("s-ready", true, true, false)
	check("s-making", true, false, false)
	check("s-failed", true, false, true)
	check("s-gone", false, false, false)
	// Gone from the cluster: it will never turn ready.
	check("s-missing", false, false, false)
}
