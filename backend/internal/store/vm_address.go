package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrPrivateIPTaken is returned when another VM of the subnet was given the address.
var ErrPrivateIPTaken = errors.New("the private ip belongs to another virtual machine")

const vmAddressSchema = `
-- The private IPs users chose for VMs; a VM without a row gets any free one.
CREATE TABLE IF NOT EXISTS vm_private_ips (
  vm_id text PRIMARY KEY REFERENCES virtual_machines(id) ON DELETE CASCADE,
  subnet_id text NOT NULL REFERENCES subnets(id) ON DELETE CASCADE,
  private_ip text NOT NULL,
  CONSTRAINT vm_private_ips_address UNIQUE (subnet_id, private_ip)
);
`

func saveChosenIP(ctx context.Context, tx pgx.Tx, vmID, subnetID, ip string) error {
	_, err := tx.Exec(ctx, `INSERT INTO vm_private_ips (vm_id, subnet_id, private_ip) VALUES ($1, $2, $3)`, vmID, subnetID, ip)
	if violatesUnique(err, "vm_private_ips_address") {
		return ErrPrivateIPTaken
	}
	return err
}

// GetChosenPrivateIP returns the private IP the user chose for a VM, empty when they left it to the network.
func (p *Postgres) GetChosenPrivateIP(ctx context.Context, vmID string) (string, error) {
	var ip string
	err := p.pool.QueryRow(ctx, `SELECT private_ip FROM vm_private_ips WHERE vm_id = $1`, vmID).Scan(&ip)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return ip, err
}
