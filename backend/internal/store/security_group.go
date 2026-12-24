package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/kloudia/kloudia/backend/internal/domain"
)

var (
	// ErrSecurityGroupInvalid is returned for a missing or too long name, or a too long description.
	ErrSecurityGroupInvalid = errors.New("security group name must be 1 to 63 characters and its description at most 255")
	// ErrSecurityGroupNameTaken is returned when the VPC already has a group with this name, ignoring case.
	ErrSecurityGroupNameTaken = errors.New("a security group with this name already exists in the vpc")
	// ErrSecurityGroupIsDefault is returned when deleting a VPC's default group.
	ErrSecurityGroupIsDefault = errors.New("the default security group cannot be deleted")
	// ErrSecurityGroupInUse is returned when deleting a group attached to a VM or container.
	ErrSecurityGroupInUse = errors.New("security group is attached to virtual machines or containers")
	// ErrSecurityGroupReferenced is returned when deleting a group that another group's rule names as its peer.
	ErrSecurityGroupReferenced = errors.New("security group is used in another group's rules")
	// ErrSecurityGroupUnknown is returned when a VM is given a group that is not in its subnet's VPC.
	ErrSecurityGroupUnknown = errors.New("security group not found in the vpc of the subnet")
	// ErrSecurityGroupRuleInvalid is returned for a malformed rule; the wrapping error says what is wrong.
	ErrSecurityGroupRuleInvalid = errors.New("invalid security group rule")
	// ErrSecurityGroupRuleExists is returned when the group already has the same rule.
	ErrSecurityGroupRuleExists = errors.New("the security group already has this rule")
	// ErrSecurityGroupRuleNotFound is returned when the group has no such rule.
	ErrSecurityGroupRuleNotFound = errors.New("security group rule not found")
)

const (
	maxSecurityGroupName        = 63
	maxSecurityGroupDescription = 255
	maxSecurityGroupRulesAdded  = 50
)

const securityGroupSchema = `
CREATE TABLE IF NOT EXISTS security_groups (
  id text PRIMARY KEY,
  network_id text NOT NULL REFERENCES networks(id) ON DELETE CASCADE,
  project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name text NOT NULL,
  description text NOT NULL DEFAULT '',
  is_default boolean NOT NULL DEFAULT false,
  ovn_name text NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS security_groups_name_lower ON security_groups (network_id, lower(name));
CREATE UNIQUE INDEX IF NOT EXISTS security_groups_one_default ON security_groups (network_id) WHERE is_default;

CREATE TABLE IF NOT EXISTS security_group_rules (
  id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
  security_group_id text NOT NULL REFERENCES security_groups(id) ON DELETE CASCADE,
  direction text NOT NULL CHECK (direction IN ('inbound', 'outbound')),
  protocol text NOT NULL CHECK (protocol IN ('tcp', 'udp', 'icmp', 'all')),
  port_min integer,
  port_max integer,
  remote_cidr text,
  remote_group_id text CONSTRAINT security_group_rules_remote_group REFERENCES security_groups(id),
  description text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  CHECK ((remote_cidr IS NULL) <> (remote_group_id IS NULL)),
  CHECK ((protocol IN ('tcp', 'udp')) = (port_min IS NOT NULL) AND (port_min IS NULL) = (port_max IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS security_group_rules_same ON security_group_rules
  (security_group_id, direction, protocol, COALESCE(port_min, 0), COALESCE(port_max, 0), COALESCE(remote_cidr, ''), COALESCE(remote_group_id, ''));

CREATE TABLE IF NOT EXISTS virtual_machine_security_groups (
  vm_id text NOT NULL REFERENCES virtual_machines(id) ON DELETE CASCADE,
  security_group_id text NOT NULL CONSTRAINT virtual_machine_security_groups_group REFERENCES security_groups(id),
  PRIMARY KEY (vm_id, security_group_id)
);
CREATE INDEX IF NOT EXISTS virtual_machine_security_groups_by_group ON virtual_machine_security_groups (security_group_id);
`

// seedDefaultSecurityGroups gives every VPC without a default group one: VMs in it reach each other and may
// open connections to anywhere, and nothing else gets in. It runs when a VPC is created and with the schema,
// for VPCs from before security groups. Existing VMs are not attached, so an upgrade cuts nothing off.
const seedDefaultSecurityGroups = `
WITH ids AS (
  SELECT n.id AS network_id, n.project_id, 'sg-' || left(replace(gen_random_uuid()::text, '-', ''), 12) AS id
  FROM networks n
  WHERE NOT EXISTS (SELECT 1 FROM security_groups g WHERE g.network_id = n.id AND g.is_default)
), created AS (
  INSERT INTO security_groups (id, network_id, project_id, name, is_default, ovn_name)
  SELECT id, network_id, project_id, 'default', true, 'kloudia-' || id FROM ids
  ON CONFLICT DO NOTHING
  RETURNING id
)
INSERT INTO security_group_rules (security_group_id, direction, protocol, remote_cidr, remote_group_id)
SELECT id, 'outbound', 'all', '0.0.0.0/0', NULL FROM created
UNION ALL
SELECT id, 'inbound', 'all', NULL, id FROM created;
`

const securityGroupSelect = `
SELECT g.id, g.project_id, g.network_id, n.name, g.name, g.description, g.is_default, g.ovn_name, g.created_at,
  (SELECT count(*) FROM security_group_rules r WHERE r.security_group_id = g.id AND r.direction = 'inbound'),
  (SELECT count(*) FROM security_group_rules r WHERE r.security_group_id = g.id AND r.direction = 'outbound'),
  (SELECT count(*) FROM virtual_machine_security_groups v WHERE v.security_group_id = g.id),
  (SELECT count(*) FROM container_security_groups c WHERE c.security_group_id = g.id)
FROM security_groups g JOIN networks n ON n.id = g.network_id
`

func scanSecurityGroup(row pgx.CollectableRow) (domain.SecurityGroup, error) {
	var g domain.SecurityGroup
	err := row.Scan(&g.ID, &g.ProjectID, &g.NetworkID, &g.NetworkName, &g.Name, &g.Description, &g.IsDefault, &g.OVNName, &g.CreatedAt,
		&g.InboundRuleCount, &g.OutboundRuleCount, &g.VMCount, &g.ContainerCount)
	return g, err
}

const securityGroupRuleSelect = `
SELECT r.security_group_id, r.id, r.direction, r.protocol, r.port_min, r.port_max, r.remote_cidr, r.remote_group_id, p.name, COALESCE(p.ovn_name, ''), r.description, r.created_at
FROM security_group_rules r LEFT JOIN security_groups p ON p.id = r.remote_group_id
`

// groupRule is a rule with the group it belongs to.
type groupRule struct {
	groupID string
	rule    domain.SecurityGroupRule
}

func scanSecurityGroupRule(row pgx.CollectableRow) (groupRule, error) {
	var g groupRule
	r := &g.rule
	err := row.Scan(&g.groupID, &r.ID, &r.Direction, &r.Protocol, &r.PortMin, &r.PortMax, &r.RemoteCIDR, &r.RemoteGroupID, &r.RemoteGroupName, &r.RemoteGroupOVNName, &r.Description, &r.CreatedAt)
	return g, err
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func queryAll[T any](ctx context.Context, q querier, scan pgx.RowToFunc[T], sql string, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}

// violatesForeignKey reports whether err is a violation of the named foreign key.
func violatesForeignKey(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503" && pgErr.ConstraintName == constraint
}

// violatesUnique reports whether err is a violation of the named unique constraint or index.
func violatesUnique(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}

// ListSecurityGroups lists a project's groups, of one VPC when networkID is set; the default group comes
// first in each VPC.
func (p *Postgres) ListSecurityGroups(ctx context.Context, projectID, networkID string) ([]domain.SecurityGroup, error) {
	return queryAll(ctx, p.pool, scanSecurityGroup, securityGroupSelect+`
WHERE g.project_id = $1 AND ($2 = '' OR g.network_id = $2)
ORDER BY n.name, g.is_default DESC, g.name`, projectID, networkID)
}

func (p *Postgres) GetSecurityGroup(ctx context.Context, projectID, groupID string) (domain.SecurityGroupDetail, error) {
	return getSecurityGroup(ctx, p.pool, projectID, groupID)
}

func getSecurityGroup(ctx context.Context, q querier, projectID, groupID string) (domain.SecurityGroupDetail, error) {
	groups, err := queryAll(ctx, q, scanSecurityGroup, securityGroupSelect+`WHERE g.project_id = $1 AND g.id = $2`, projectID, groupID)
	if err != nil {
		return domain.SecurityGroupDetail{}, err
	}
	if len(groups) == 0 {
		return domain.SecurityGroupDetail{}, ErrNotFound
	}
	rules, err := queryAll(ctx, q, scanSecurityGroupRule, securityGroupRuleSelect+`WHERE r.security_group_id = $1 ORDER BY r.created_at, r.id`, groupID)
	if err != nil {
		return domain.SecurityGroupDetail{}, err
	}
	detail := domain.SecurityGroupDetail{SecurityGroup: groups[0], Rules: []domain.SecurityGroupRule{}}
	for _, r := range rules {
		detail.Rules = append(detail.Rules, r.rule)
	}
	return detail, nil
}

// ListAllSecurityGroups lists every project's groups with their rules, to write them all to the cluster.
func (p *Postgres) ListAllSecurityGroups(ctx context.Context) ([]domain.SecurityGroupDetail, error) {
	// One snapshot, so a group is never paired with rules from a different moment.
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	groups, err := queryAll(ctx, tx, scanSecurityGroup, securityGroupSelect+`ORDER BY g.id`)
	if err != nil {
		return nil, err
	}
	rules, err := queryAll(ctx, tx, scanSecurityGroupRule, securityGroupRuleSelect+`ORDER BY r.created_at, r.id`)
	if err != nil {
		return nil, err
	}
	byGroup := map[string][]domain.SecurityGroupRule{}
	for _, r := range rules {
		byGroup[r.groupID] = append(byGroup[r.groupID], r.rule)
	}
	details := make([]domain.SecurityGroupDetail, 0, len(groups))
	for _, g := range groups {
		details = append(details, domain.SecurityGroupDetail{SecurityGroup: g, Rules: byGroup[g.ID]})
	}
	return details, nil
}

// CreateSecurityGroup creates a group that allows all outbound traffic and nothing inbound.
func (p *Postgres) CreateSecurityGroup(ctx context.Context, projectID, networkID, name, description string) (domain.SecurityGroupDetail, error) {
	name, description = strings.TrimSpace(name), strings.TrimSpace(description)
	if name == "" || utf8.RuneCountInString(name) > maxSecurityGroupName || utf8.RuneCountInString(description) > maxSecurityGroupDescription {
		return domain.SecurityGroupDetail{}, ErrSecurityGroupInvalid
	}
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return domain.SecurityGroupDetail{}, err
	}
	id := "sg-" + hex.EncodeToString(raw)

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.SecurityGroupDetail{}, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
INSERT INTO security_groups (id, network_id, project_id, name, description, ovn_name)
SELECT $1, id, project_id, $4, $5, 'kloudia-' || $1 FROM networks WHERE project_id = $2 AND id = $3`, id, projectID, networkID, name, description)
	if isUniqueViolation(err) {
		return domain.SecurityGroupDetail{}, ErrSecurityGroupNameTaken
	}
	if err != nil {
		return domain.SecurityGroupDetail{}, err
	}
	if tag.RowsAffected() == 0 {
		return domain.SecurityGroupDetail{}, ErrNotFound
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO security_group_rules (security_group_id, direction, protocol, remote_cidr) VALUES ($1, 'outbound', 'all', '0.0.0.0/0')`, id); err != nil {
		return domain.SecurityGroupDetail{}, err
	}
	detail, err := getSecurityGroup(ctx, tx, projectID, id)
	if err != nil {
		return domain.SecurityGroupDetail{}, err
	}
	return detail, tx.Commit(ctx)
}

// DeleteSecurityGroup deletes a group no VM and no other group uses. The foreign keys decide, so a VM created
// at the same moment cannot end up with a deleted group.
func (p *Postgres) DeleteSecurityGroup(ctx context.Context, projectID, groupID string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var isDefault bool
	err = tx.QueryRow(ctx, `SELECT is_default FROM security_groups WHERE project_id = $1 AND id = $2 FOR UPDATE`, projectID, groupID).Scan(&isDefault)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if isDefault {
		return ErrSecurityGroupIsDefault
	}
	// The group's own rules go first: one of them may name the group itself.
	if _, err := tx.Exec(ctx, `DELETE FROM security_group_rules WHERE security_group_id = $1`, groupID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM security_groups WHERE id = $1`, groupID)
	switch {
	case violatesForeignKey(err, "virtual_machine_security_groups_group"), violatesForeignKey(err, "container_security_groups_group"):
		return ErrSecurityGroupInUse
	case violatesForeignKey(err, "security_group_rules_remote_group"):
		return ErrSecurityGroupReferenced
	case err != nil:
		return err
	}
	return tx.Commit(ctx)
}

// normalizeSecurityGroupRule validates a rule and masks its CIDR. Whether a peer group exists is checked when
// the rule is saved.
func normalizeSecurityGroupRule(in domain.SecurityGroupRuleInput) (domain.SecurityGroupRuleInput, error) {
	invalid := func(message string) (domain.SecurityGroupRuleInput, error) {
		return domain.SecurityGroupRuleInput{}, fmt.Errorf("%w: %s", ErrSecurityGroupRuleInvalid, message)
	}
	if in.Direction != "inbound" && in.Direction != "outbound" {
		return invalid("direction must be inbound or outbound")
	}
	switch in.Protocol {
	case "tcp", "udp":
		if in.PortMin == nil || in.PortMax == nil || *in.PortMin < 1 || *in.PortMax > 65535 || *in.PortMin > *in.PortMax {
			return invalid("tcp and udp need portMin and portMax between 1 and 65535, portMin not above portMax")
		}
	case "icmp", "all":
		if in.PortMin != nil || in.PortMax != nil {
			return invalid("only tcp and udp take ports")
		}
	default:
		return invalid("protocol must be tcp, udp, icmp or all")
	}
	if (in.RemoteCIDR == nil) == (in.RemoteGroupID == nil) {
		return invalid("exactly one of remoteCidr and remoteGroupId is required")
	}
	if in.RemoteCIDR != nil {
		cidr := strings.TrimSpace(*in.RemoteCIDR)
		if addr, err := netip.ParseAddr(cidr); err == nil && addr.Is4() {
			cidr += "/32"
		}
		cidr, err := normalizeCIDR(cidr)
		if err != nil {
			return invalid("remoteCidr must be an ipv4 cidr")
		}
		in.RemoteCIDR = &cidr
	}
	in.Description = strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(in.Description) > maxSecurityGroupDescription {
		return invalid("description must be at most 255 characters")
	}
	return in, nil
}

// AddSecurityGroupRules adds rules to a group: all of them, or none when one is refused.
func (p *Postgres) AddSecurityGroupRules(ctx context.Context, projectID, groupID string, inputs []domain.SecurityGroupRuleInput) ([]domain.SecurityGroupRule, error) {
	if len(inputs) == 0 || len(inputs) > maxSecurityGroupRulesAdded {
		return nil, fmt.Errorf("%w: add 1 to %d rules at a time", ErrSecurityGroupRuleInvalid, maxSecurityGroupRulesAdded)
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var networkID string
	err = tx.QueryRow(ctx, `SELECT network_id FROM security_groups WHERE project_id = $1 AND id = $2`, projectID, groupID).Scan(&networkID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rules := make([]domain.SecurityGroupRule, 0, len(inputs))
	for i, input := range inputs {
		rule, err := addSecurityGroupRule(ctx, tx, networkID, groupID, input)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		rules = append(rules, rule)
	}
	return rules, tx.Commit(ctx)
}

func addSecurityGroupRule(ctx context.Context, tx pgx.Tx, networkID, groupID string, input domain.SecurityGroupRuleInput) (domain.SecurityGroupRule, error) {
	in, err := normalizeSecurityGroupRule(input)
	if err != nil {
		return domain.SecurityGroupRule{}, err
	}
	unknownPeer := fmt.Errorf("%w: remoteGroupId is not a security group in this vpc", ErrSecurityGroupRuleInvalid)
	if in.RemoteGroupID != nil {
		var known bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM security_groups WHERE id = $1 AND network_id = $2)`, *in.RemoteGroupID, networkID).Scan(&known); err != nil {
			return domain.SecurityGroupRule{}, err
		}
		if !known {
			return domain.SecurityGroupRule{}, unknownPeer
		}
	}
	var ruleID string
	// clock_timestamp, unlike now, moves on within a transaction, so rules added together keep their order.
	err = tx.QueryRow(ctx, `
INSERT INTO security_group_rules (security_group_id, direction, protocol, port_min, port_max, remote_cidr, remote_group_id, description, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, clock_timestamp())
RETURNING id`, groupID, in.Direction, in.Protocol, in.PortMin, in.PortMax, in.RemoteCIDR, in.RemoteGroupID, in.Description).Scan(&ruleID)
	switch {
	case isUniqueViolation(err):
		return domain.SecurityGroupRule{}, ErrSecurityGroupRuleExists
	case violatesForeignKey(err, "security_group_rules_remote_group"): // deleted since the check
		return domain.SecurityGroupRule{}, unknownPeer
	case err != nil:
		return domain.SecurityGroupRule{}, err
	}
	return getSecurityGroupRule(ctx, tx, groupID, ruleID)
}

func getSecurityGroupRule(ctx context.Context, q querier, groupID, ruleID string) (domain.SecurityGroupRule, error) {
	rules, err := queryAll(ctx, q, scanSecurityGroupRule, securityGroupRuleSelect+`WHERE r.security_group_id = $1 AND r.id = $2`, groupID, ruleID)
	if err != nil {
		return domain.SecurityGroupRule{}, err
	}
	if len(rules) == 0 {
		return domain.SecurityGroupRule{}, ErrSecurityGroupRuleNotFound
	}
	return rules[0].rule, nil
}

// DeleteSecurityGroupRule deletes a rule and returns it, so the caller can restore it.
func (p *Postgres) DeleteSecurityGroupRule(ctx context.Context, projectID, groupID, ruleID string) (domain.SecurityGroupRule, error) {
	rule, err := getSecurityGroupRule(ctx, p.pool, groupID, ruleID)
	if err != nil {
		return domain.SecurityGroupRule{}, err
	}
	tag, err := p.pool.Exec(ctx, `
DELETE FROM security_group_rules r USING security_groups g
WHERE r.id = $1 AND r.security_group_id = $2 AND g.id = r.security_group_id AND g.project_id = $3`, ruleID, groupID, projectID)
	if err != nil {
		return domain.SecurityGroupRule{}, err
	}
	if tag.RowsAffected() == 0 {
		return domain.SecurityGroupRule{}, ErrSecurityGroupRuleNotFound
	}
	return rule, nil
}

// RestoreSecurityGroupRule puts back a rule DeleteSecurityGroupRule removed, with its ID and creation time.
func (p *Postgres) RestoreSecurityGroupRule(ctx context.Context, groupID string, r domain.SecurityGroupRule) error {
	_, err := p.pool.Exec(ctx, `
INSERT INTO security_group_rules (id, security_group_id, direction, protocol, port_min, port_max, remote_cidr, remote_group_id, description, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		r.ID, groupID, r.Direction, r.Protocol, r.PortMin, r.PortMax, r.RemoteCIDR, r.RemoteGroupID, r.Description, r.CreatedAt)
	return err
}

// ListSecurityGroupVMs lists the VMs a group is attached to, each with all of its groups.
func (p *Postgres) ListSecurityGroupVMs(ctx context.Context, projectID, groupID string) ([]domain.SecurityGroupVM, error) {
	rows, err := p.pool.Query(ctx, `
SELECT vm.id, vm.name, s.id, s.name, g.id, g.name, g.ovn_name
FROM virtual_machine_security_groups this
JOIN virtual_machines vm ON vm.id = this.vm_id
JOIN subnets s ON s.id = vm.subnet_id
JOIN virtual_machine_security_groups every ON every.vm_id = vm.id
JOIN security_groups g ON g.id = every.security_group_id
WHERE this.security_group_id = $1 AND vm.project_id = $2
ORDER BY vm.name, vm.id, g.is_default DESC, g.name`, groupID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	vms := []domain.SecurityGroupVM{}
	for rows.Next() {
		var vm domain.SecurityGroupVM
		var ref domain.SecurityGroupRef
		if err := rows.Scan(&vm.ID, &vm.Name, &vm.SubnetID, &vm.SubnetName, &ref.ID, &ref.Name, &ref.OVNName); err != nil {
			return nil, err
		}
		if len(vms) == 0 || vms[len(vms)-1].ID != vm.ID {
			vms = append(vms, vm)
		}
		last := &vms[len(vms)-1]
		last.SecurityGroups = append(last.SecurityGroups, ref)
	}
	return vms, rows.Err()
}

// groupAttachment is a table that attaches security groups to a kind of resource.
type groupAttachment struct {
	table, column, groupKey string
}

var (
	vmGroups        = groupAttachment{"virtual_machine_security_groups", "vm_id", "virtual_machine_security_groups_group"}
	containerGroups = groupAttachment{"container_security_groups", "container_id", "container_security_groups_group"}
)

func (p *Postgres) ListVirtualMachineSecurityGroups(ctx context.Context, projectID, vmID string) ([]domain.SecurityGroupRef, error) {
	return listAttachedGroups(ctx, p.pool, vmGroups, projectID, vmID)
}

func listAttachedGroups(ctx context.Context, q querier, to groupAttachment, projectID, id string) ([]domain.SecurityGroupRef, error) {
	return queryAll(ctx, q, func(row pgx.CollectableRow) (domain.SecurityGroupRef, error) {
		var ref domain.SecurityGroupRef
		err := row.Scan(&ref.ID, &ref.Name, &ref.OVNName)
		return ref, err
	}, `
SELECT g.id, g.name, g.ovn_name
FROM `+to.table+` a JOIN security_groups g ON g.id = a.security_group_id
WHERE a.`+to.column+` = $1 AND g.project_id = $2
ORDER BY g.is_default DESC, g.name`, id, projectID)
}

// SetVirtualMachineSecurityGroups replaces a VM's groups. No groups is allowed here only to roll back a VM
// from before security groups; the API requires at least one.
func (p *Postgres) SetVirtualMachineSecurityGroups(ctx context.Context, projectID, vmID string, groupIDs []string) ([]domain.SecurityGroupRef, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var networkID string
	err = tx.QueryRow(ctx, `
SELECT COALESCE((SELECT network_id FROM subnets WHERE id = vm.subnet_id), '')
FROM virtual_machines vm WHERE vm.project_id = $1 AND vm.id = $2 FOR UPDATE`, projectID, vmID).Scan(&networkID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	refs, err := replaceAttachedGroups(ctx, tx, vmGroups, projectID, vmID, networkID, groupIDs)
	if err != nil {
		return nil, err
	}
	return refs, tx.Commit(ctx)
}

// replaceAttachedGroups saves groupIDs, which must all be in networkID, as the groups of a resource.
func replaceAttachedGroups(ctx context.Context, tx pgx.Tx, to groupAttachment, projectID, id, networkID string, groupIDs []string) ([]domain.SecurityGroupRef, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM `+to.table+` WHERE `+to.column+` = $1`, id); err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, id := range groupIDs {
		wanted[id] = true
	}
	if len(wanted) > 0 {
		tag, err := tx.Exec(ctx, `
INSERT INTO `+to.table+` (`+to.column+`, security_group_id)
SELECT $1, id FROM security_groups WHERE id = ANY($2) AND network_id = $3`, id, groupIDs, networkID)
		if violatesForeignKey(err, to.groupKey) { // deleted at the same moment
			return nil, ErrSecurityGroupUnknown
		}
		if err != nil {
			return nil, err
		}
		if int(tag.RowsAffected()) != len(wanted) {
			return nil, ErrSecurityGroupUnknown
		}
	}
	return listAttachedGroups(ctx, tx, to, projectID, id)
}

// defaultSecurityGroupID returns the VPC's default group.
func defaultSecurityGroupID(ctx context.Context, tx pgx.Tx, networkID string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM security_groups WHERE network_id = $1 AND is_default`, networkID).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("default security group of %s: %w", networkID, err)
	}
	return id, nil
}
