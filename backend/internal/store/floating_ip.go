package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

var (
	// ErrFloatingIPExhausted is returned when every address of the range is allocated.
	ErrFloatingIPExhausted = errors.New("no floating ip addresses are left")
	// ErrFloatingIPAttached is returned when releasing or attaching a floating IP that is attached.
	ErrFloatingIPAttached = errors.New("the floating ip is attached; detach it first")
	// ErrTargetHasFloatingIP is returned when attaching a second floating IP to a target.
	ErrTargetHasFloatingIP = errors.New("the target already has a floating ip")
	// ErrFloatingIPTargetGone is returned when the target was deleted before the floating IP was attached.
	ErrFloatingIPTargetGone = errors.New("the target was not found")
)

const floatingIPSchema = `
CREATE TABLE IF NOT EXISTS floating_ips (
  id text PRIMARY KEY,
  project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  address inet NOT NULL UNIQUE,
  target_type text,
  target_id text,
  network_id text REFERENCES networks(id),
  private_ip text,
  ovn_name text UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now(),
  CHECK (num_nonnulls(target_type, target_id, network_id, private_ip, ovn_name) IN (0, 5))
);
CREATE UNIQUE INDEX IF NOT EXISTS floating_ips_one_per_target ON floating_ips (target_type, target_id);
`

const floatingIPSelect = `
SELECT f.id, f.project_id, host(f.address), f.created_at,
  f.target_type, f.target_id, COALESCE(vm.name, lb.name, c.name, f.target_id), f.network_id, n.name, f.private_ip, f.ovn_name
FROM floating_ips f
LEFT JOIN networks n ON n.id = f.network_id
LEFT JOIN virtual_machines vm ON f.target_type = 'vm' AND vm.id = f.target_id
LEFT JOIN load_balancers lb ON f.target_type = 'load_balancer' AND lb.id = f.target_id
LEFT JOIN containers c ON f.target_type = 'container' AND c.id = f.target_id
`

func scanFloatingIP(row pgx.CollectableRow) (domain.FloatingIP, error) {
	f := domain.FloatingIP{Status: "Available"}
	var kind, id, name, networkID, networkName, privateIP, ovnName *string
	if err := row.Scan(&f.ID, &f.ProjectID, &f.Address, &f.CreatedAt, &kind, &id, &name, &networkID, &networkName, &privateIP, &ovnName); err != nil {
		return f, err
	}
	if kind != nil {
		f.Status = "Provisioning"
		f.Target = &domain.FloatingIPTarget{Type: *kind, ID: *id, Name: *name, NetworkID: *networkID, NetworkName: *networkName, PrivateIP: *privateIP, OVNName: *ovnName}
	}
	return f, nil
}

func randomID() (string, error) {
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func (p *Postgres) ListFloatingIPs(ctx context.Context, projectID string) ([]domain.FloatingIP, error) {
	return queryAll(ctx, p.pool, scanFloatingIP, floatingIPSelect+`WHERE f.project_id = $1 ORDER BY f.address`, projectID)
}

func (p *Postgres) GetFloatingIP(ctx context.Context, projectID, id string) (domain.FloatingIP, error) {
	return oneFloatingIP(ctx, p.pool, `WHERE f.project_id = $1 AND f.id = $2`, projectID, id)
}

// GetFloatingIPOfTarget returns the floating IP attached to a target, or ErrNotFound.
func (p *Postgres) GetFloatingIPOfTarget(ctx context.Context, projectID, targetType, targetID string) (domain.FloatingIP, error) {
	return oneFloatingIP(ctx, p.pool, `WHERE f.project_id = $1 AND f.target_type = $2 AND f.target_id = $3`, projectID, targetType, targetID)
}

func oneFloatingIP(ctx context.Context, q querier, where string, args ...any) (domain.FloatingIP, error) {
	found, err := queryAll(ctx, q, scanFloatingIP, floatingIPSelect+where, args...)
	if err != nil {
		return domain.FloatingIP{}, err
	}
	if len(found) == 0 {
		return domain.FloatingIP{}, ErrNotFound
	}
	return found[0], nil
}

// ListNetworkFloatingIPs lists the floating IPs attached in the VPC with this cluster name.
func (p *Postgres) ListNetworkFloatingIPs(ctx context.Context, ovnVPCName string) ([]domain.FloatingIP, error) {
	return queryAll(ctx, p.pool, scanFloatingIP, floatingIPSelect+`WHERE n.ovn_vpc_name = $1 ORDER BY f.address`, ovnVPCName)
}

// ListFloatingIPNetworks lists every VPC that has attached floating IPs, to write them all to the cluster.
func (p *Postgres) ListFloatingIPNetworks(ctx context.Context) ([]domain.FloatingIPNetwork, error) {
	attached, err := queryAll(ctx, p.pool, scanFloatingIP, floatingIPSelect+`WHERE f.network_id IS NOT NULL ORDER BY f.network_id, f.address`)
	if err != nil {
		return nil, err
	}
	var out []domain.FloatingIPNetwork
	for _, f := range attached {
		if len(out) == 0 || out[len(out)-1].Network.ID != f.Target.NetworkID {
			network, err := p.GetNetwork(ctx, f.ProjectID, f.Target.NetworkID)
			if err != nil {
				return nil, err
			}
			subnets, err := p.ListSubnets(ctx, f.ProjectID, network.ID)
			if err != nil {
				return nil, err
			}
			entry := domain.FloatingIPNetwork{Network: network}
			for _, s := range subnets {
				if s.Type == "public" {
					entry.PublicSubnets = append(entry.PublicSubnets, s)
				}
			}
			out = append(out, entry)
		}
		last := &out[len(out)-1]
		last.FloatingIPs = append(last.FloatingIPs, f)
	}
	return out, nil
}

// AllocateFloatingIP gives a project the lowest free address of ranges.
func (p *Postgres) AllocateFloatingIP(ctx context.Context, projectID string, ranges []domain.IPRange) (domain.FloatingIP, error) {
	suffix, err := randomID()
	if err != nil {
		return domain.FloatingIP{}, err
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.FloatingIP{}, err
	}
	defer tx.Rollback(ctx)
	// Allocations wait for each other, so two at once do not pick the same address.
	if _, err := tx.Exec(ctx, `LOCK TABLE floating_ips IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return domain.FloatingIP{}, err
	}
	addresses, err := queryAll(ctx, tx, pgx.RowTo[string], `SELECT host(address) FROM floating_ips`)
	if err != nil {
		return domain.FloatingIP{}, err
	}
	used := make(map[string]bool, len(addresses))
	for _, a := range addresses {
		used[a] = true
	}
	address := ""
	for _, r := range ranges {
		for a := r.First; address == "" && a.IsValid() && a.Compare(r.Last) <= 0; a = a.Next() {
			if !used[a.String()] {
				address = a.String()
			}
		}
	}
	if address == "" {
		return domain.FloatingIP{}, ErrFloatingIPExhausted
	}
	id := "fip-" + suffix
	tag, err := tx.Exec(ctx, `INSERT INTO floating_ips (id, project_id, address) SELECT $1, id, $3::text::inet FROM projects WHERE id = $2`, id, projectID, address)
	if err != nil {
		return domain.FloatingIP{}, err
	}
	if tag.RowsAffected() == 0 {
		return domain.FloatingIP{}, ErrNotFound
	}
	f, err := oneFloatingIP(ctx, tx, `WHERE f.id = $1`, id)
	if err != nil {
		return domain.FloatingIP{}, err
	}
	return f, tx.Commit(ctx)
}

// ReleaseFloatingIP gives back an address that is attached to nothing.
func (p *Postgres) ReleaseFloatingIP(ctx context.Context, projectID, id string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM floating_ips WHERE project_id = $1 AND id = $2 AND target_id IS NULL`, projectID, id)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	if _, err := p.GetFloatingIP(ctx, projectID, id); err != nil {
		return err
	}
	return ErrFloatingIPAttached
}

// AttachFloatingIP saves a floating IP's target. A VM, load balancer or container must still exist.
func (p *Postgres) AttachFloatingIP(ctx context.Context, projectID, id string, target domain.FloatingIPTarget) (domain.FloatingIP, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.FloatingIP{}, err
	}
	defer tx.Rollback(ctx)
	before, err := oneFloatingIP(ctx, tx, `WHERE f.project_id = $1 AND f.id = $2 FOR UPDATE OF f`, projectID, id)
	if err != nil {
		return domain.FloatingIP{}, err
	}
	if before.Target != nil {
		return domain.FloatingIP{}, ErrFloatingIPAttached
	}
	target.OVNName = "fjord-fip-" + strings.ReplaceAll(before.Address, ".", "-")
	// Locked, so the target cannot be deleted before the attachment is saved.
	table := map[string]string{
		domain.FloatingIPTargetVM: "virtual_machines", domain.FloatingIPTargetLoadBalancer: "load_balancers", domain.FloatingIPTargetContainer: "containers",
	}[target.Type]
	if table != "" {
		// Its deletion takes it off its floating IP before it is marked, and not again.
		alive := ""
		if table == "containers" {
			alive = " AND NOT deleting"
		}
		tag, err := tx.Exec(ctx, `SELECT 1 FROM `+table+` WHERE project_id = $1 AND id = $2`+alive+` FOR SHARE`, projectID, target.ID)
		if err != nil {
			return domain.FloatingIP{}, err
		}
		if tag.RowsAffected() == 0 {
			return domain.FloatingIP{}, ErrFloatingIPTargetGone
		}
	}
	_, err = tx.Exec(ctx, `
UPDATE floating_ips SET target_type = $2, target_id = $3, network_id = $4, private_ip = $5, ovn_name = $6 WHERE id = $1`,
		id, target.Type, target.ID, target.NetworkID, target.PrivateIP, target.OVNName)
	if isUniqueViolation(err) {
		return domain.FloatingIP{}, ErrTargetHasFloatingIP
	}
	if err != nil {
		return domain.FloatingIP{}, err
	}
	f, err := oneFloatingIP(ctx, tx, `WHERE f.id = $1`, id)
	if err != nil {
		return domain.FloatingIP{}, err
	}
	return f, tx.Commit(ctx)
}

// DetachFloatingIP clears a floating IP's target.
func (p *Postgres) DetachFloatingIP(ctx context.Context, projectID, id string) error {
	_, err := p.pool.Exec(ctx, `
UPDATE floating_ips SET target_type = NULL, target_id = NULL, network_id = NULL, private_ip = NULL, ovn_name = NULL
WHERE project_id = $1 AND id = $2`, projectID, id)
	return err
}
