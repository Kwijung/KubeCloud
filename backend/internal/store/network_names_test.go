package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Names that make the same ID are refused as taken, instead of failing as a database error.
func TestPostgresRefusesTakenNetworkAndSubnetNames(t *testing.T) {
	db, _ := openStoreTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	name := "names-" + time.Now().Format("150405000000")
	network, err := db.CreateNetwork(ctx, "platform", name, "10.31.0.0/16")
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	defer func() { _, _ = db.DeleteNetwork(context.Background(), "platform", network.ID, nil) }()
	if _, err := db.CreateNetwork(ctx, "platform", " "+name+" ", "10.32.0.0/16"); !errors.Is(err, ErrNetworkNameTaken) {
		t.Fatalf("expected ErrNetworkNameTaken, got %v", err)
	}

	subnet, err := db.CreateSubnet(ctx, "platform", network.ID, "web", "10.31.1.0/24", "private", "")
	if err != nil {
		t.Fatalf("create subnet: %v", err)
	}
	defer func() { _, _ = db.DeleteSubnet(context.Background(), "platform", subnet.ID, nil) }()
	if _, err := db.CreateSubnet(ctx, "platform", network.ID, "Web", "10.31.2.0/24", "private", ""); !errors.Is(err, ErrSubnetNameTaken) {
		t.Fatalf("expected ErrSubnetNameTaken, got %v", err)
	}
	if _, err := db.CreateSubnet(ctx, "platform", network.ID, "tiny", "10.31.3.0/29", "private", ""); !errors.Is(err, ErrSubnetCIDRInvalid) {
		t.Fatalf("expected ErrSubnetCIDRInvalid for a /29, got %v", err)
	}
}

func TestResourceKey(t *testing.T) {
	for name, want := range map[string]string{"web_1": "web-1", " Web-1 ": "web-1", "웹": "", "a--b": "a--b"} {
		if got := ResourceKey(name); got != want {
			t.Errorf("ResourceKey(%q) = %q, want %q", name, got, want)
		}
	}
}
