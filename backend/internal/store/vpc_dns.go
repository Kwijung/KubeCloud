package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// ErrSubnetHostsDNS is returned when deleting a subnet that has the pod of its VPC's DNS server.
var ErrSubnetHostsDNS = errors.New("subnet hosts the vpc dns server")

const vpcDNSSchema = `
-- The DNS server of a VPC. There is a row for as long as the cluster may have the server.
CREATE TABLE IF NOT EXISTS vpc_dns (
  network_id text PRIMARY KEY REFERENCES networks(id) ON DELETE CASCADE,
  -- No cascade: the server has to leave a subnet before that is deleted.
  subnet_id text NOT NULL CONSTRAINT vpc_dns_subnet REFERENCES subnets(id),
  private_ip text NOT NULL
);
`

// ListVPCDNS lists the DNS servers of all VPCs.
func (p *Postgres) ListVPCDNS(ctx context.Context) ([]domain.VPCDNS, error) {
	return p.queryVPCDNS(ctx, `ORDER BY n.id`)
}

// GetVPCDNS returns the DNS server of a VPC, or ErrNotFound when it has none.
func (p *Postgres) GetVPCDNS(ctx context.Context, networkID string) (domain.VPCDNS, error) {
	list, err := p.queryVPCDNS(ctx, `WHERE n.id = $1`, networkID)
	if err != nil {
		return domain.VPCDNS{}, err
	}
	if len(list) == 0 {
		return domain.VPCDNS{}, ErrNotFound
	}
	return list[0], nil
}

func (p *Postgres) queryVPCDNS(ctx context.Context, where string, args ...any) ([]domain.VPCDNS, error) {
	list, err := queryAll(ctx, p.pool, func(row pgx.CollectableRow) (domain.VPCDNS, error) {
		var d domain.VPCDNS
		n, s := &d.Network, &d.Subnet
		err := row.Scan(&n.ID, &n.ProjectID, &n.Name, &n.CIDR, &n.OVNVPCName, &n.Status, &n.CreatedAt,
			&s.ID, &s.NetworkID, &s.ProjectID, &s.Name, &s.CIDR, &s.Gateway, &s.Type, &s.OVNSubnetName, &s.NADName, &s.Status, &s.CreatedAt,
			&d.PrivateIP)
		return d, err
	}, `
SELECT n.id, n.project_id, n.name, COALESCE(n.cidr, ''), n.ovn_vpc_name, n.status, n.created_at,
  s.id, s.network_id, s.project_id, s.name, s.cidr, s.gateway, s.type, s.ovn_subnet_name, s.nad_name, s.status, s.created_at,
  d.private_ip
FROM vpc_dns d
JOIN networks n ON n.id = d.network_id
JOIN subnets s ON s.id = d.subnet_id
`+where, args...)
	if err != nil || len(list) == 0 {
		return list, err
	}
	ids := make([]string, len(list))
	byID := make(map[string]*domain.VPCDNS, len(list))
	for i := range list {
		ids[i] = list[i].Network.ID
		byID[ids[i]] = &list[i]
	}
	subnets, err := queryAll(ctx, p.pool, func(row pgx.CollectableRow) (s domain.Subnet, err error) {
		err = row.Scan(&s.ID, &s.NetworkID, &s.ProjectID, &s.Name, &s.CIDR, &s.Gateway, &s.Type, &s.OVNSubnetName, &s.NADName, &s.Status, &s.CreatedAt)
		return s, err
	}, `
SELECT id, network_id, project_id, name, cidr, gateway, type, ovn_subnet_name, nad_name, status, created_at
FROM subnets
WHERE network_id = ANY($1) AND type = 'public'
ORDER BY created_at, id`, ids)
	if err != nil {
		return nil, err
	}
	for _, s := range subnets {
		d := byID[s.NetworkID]
		d.PublicSubnets = append(d.PublicSubnets, s)
	}
	type vmOf struct {
		networkID string
		vm        domain.VirtualMachine
	}
	vms, err := queryAll(ctx, p.pool, func(row pgx.CollectableRow) (v vmOf, err error) {
		err = row.Scan(&v.networkID, &v.vm.ID, &v.vm.Name)
		return v, err
	}, `
SELECT s.network_id, v.id, v.name
FROM virtual_machines v
JOIN subnets s ON s.id = v.subnet_id
WHERE s.network_id = ANY($1)
ORDER BY v.id`, ids)
	if err != nil {
		return nil, err
	}
	for _, v := range vms {
		d := byID[v.networkID]
		d.VMs = append(d.VMs, v.vm)
	}
	return list, nil
}

// VPCDNSAddress returns the private IP of a VPC's DNS server by the VPC's cluster name, empty when it has none.
func (p *Postgres) VPCDNSAddress(ctx context.Context, ovnVPCName string) (string, error) {
	var ip string
	err := p.pool.QueryRow(ctx, `
SELECT d.private_ip FROM vpc_dns d JOIN networks n ON n.id = d.network_id WHERE n.ovn_vpc_name = $1`, ovnVPCName).Scan(&ip)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return ip, err
}

// ListNetworksWithoutDNS lists the VPCs that have a subnet but no DNS server.
func (p *Postgres) ListNetworksWithoutDNS(ctx context.Context) ([]domain.Network, error) {
	return queryAll(ctx, p.pool, func(row pgx.CollectableRow) (n domain.Network, err error) {
		err = row.Scan(&n.ID, &n.ProjectID, &n.Name, &n.CIDR, &n.OVNVPCName, &n.Status, &n.CreatedAt)
		return n, err
	}, `
SELECT id, project_id, name, COALESCE(cidr, ''), ovn_vpc_name, status, created_at
FROM networks n
WHERE EXISTS (SELECT 1 FROM subnets s WHERE s.network_id = n.id)
  AND NOT EXISTS (SELECT 1 FROM vpc_dns d WHERE d.network_id = n.id)
ORDER BY id`)
}

// SaveVPCDNS saves where a VPC's DNS server is, or is to be.
func (p *Postgres) SaveVPCDNS(ctx context.Context, networkID, subnetID, privateIP string) error {
	tag, err := p.pool.Exec(ctx, `
INSERT INTO vpc_dns (network_id, subnet_id, private_ip)
SELECT network_id, id, $3 FROM subnets WHERE network_id = $1 AND id = $2
ON CONFLICT (network_id) DO UPDATE SET subnet_id = EXCLUDED.subnet_id, private_ip = EXCLUDED.private_ip`, networkID, subnetID, privateIP)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (p *Postgres) DeleteVPCDNS(ctx context.Context, networkID string) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM vpc_dns WHERE network_id = $1`, networkID)
	return err
}
