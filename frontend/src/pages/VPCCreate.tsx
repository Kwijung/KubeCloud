import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Plus, Trash2 } from "lucide-react";
import type { FormEvent } from "react";
import { useEffect, useState } from "react";
import { useNavigate } from "react-router-dom";
import { ApiError, api } from "../api";
import type { SubnetInput } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, usePublicSubnets, useVPCNetworking } from "../app/queries";
import type { Range } from "../cidr";
import { contains, nextFreeBlock, overlaps, parseCidr } from "../cidr";
import { fill } from "../format";
import { useI18n } from "../i18n";
import type { Messages } from "../i18n";
import { NetworkingOffNotice } from "./networkingOff";
import { Alert, Button, Card, DescriptionList, Field, IconButton, Input, PageHeader, Segmented } from "../ui";

type SubnetRow = SubnetInput & { key: number };

// Names become resource IDs, so they keep to what Kubernetes allows in a name.
const namePattern = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;
const privateRanges = ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"].map((cidr) => parseCidr(cidr) as Range);

export function VPCCreate() {
  const { t, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const networking = useVPCNetworking();
  const publicAllowed = usePublicSubnets();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [name, setName] = useState("");
  const [cidr, setCidr] = useState("10.20.0.0/16");
  const [rows, setRows] = useState<SubnetRow[]>([
    // Start with a public subnet only where it can get out.
    publicAllowed
      ? { key: 1, name: "public", cidr: "10.20.1.0/24", type: "public" }
      : { key: 1, name: "app", cidr: "10.20.1.0/24", type: "private" },
    { key: 2, name: "private", cidr: "10.20.2.0/24", type: "private" },
  ]);
  const [nextKey, setNextKey] = useState(3);
  // Health can arrive after the page opened with a public row: public subnets cannot be made here, so make them private.
  useEffect(() => {
    if (!publicAllowed) {
      setRows((current) => (current.some((row) => row.type === "public") ? current.map((row) => ({ ...row, type: "private" })) : current));
    }
  }, [publicAllowed]);

  const vpc = parseCidr(cidr);
  const cidrError = checkVpcCidr(cidr, vpc, t);
  const nameError = name.trim() === "" ? undefined : namePattern.test(name.trim()) ? undefined : t.checkNameRule;
  const ranges = rows.map((row) => parseCidr(row.cidr));
  const rowErrors = rows.map((row, index) => checkSubnet(row, index, rows, ranges, vpc, publicAllowed, t));
  const block = !networking
    ? t.networkingOffTitle
    : name.trim() === "" || nameError
      ? t.vpcFixName
      : cidrError
        ? t.vpcFixCidr
        : rowErrors.some((errors) => errors.name || errors.cidr || errors.type)
          ? t.vpcFixSubnets
          : "";

  const update = (key: number, patch: Partial<SubnetInput>) =>
    setRows((current) => current.map((row) => (row.key === key ? { ...row, ...patch } : row)));
  function addRow() {
    setRows((current) => [...current, { key: nextKey, name: `subnet-${nextKey}`, cidr: nextFreeBlock(vpc, ranges), type: "private" }]);
    setNextKey(nextKey + 1);
  }

  const create = useMutation({
    mutationFn: () =>
      api.createNetwork(projectId, {
        name: name.trim(),
        cidr: cidr.trim(),
        subnets: rows.map((row) => ({ name: row.name.trim(), cidr: row.cidr.trim(), type: row.type })),
      }),
    onSuccess: async (network) => {
      // Invalidating does not restart a first load that is still running, and its answer may lack the new VPC.
      await queryClient.cancelQueries({ queryKey: keys.networks(projectId) });
      void queryClient.invalidateQueries({ queryKey: keys.networks(projectId) });
      navigate(projectPath(projectId, `vpcs/${network.id}`));
    },
  });

  function submit(event: FormEvent) {
    event.preventDefault();
    if (!block && !create.isPending) {
      create.mutate();
    }
  }

  const publicCount = rows.filter((row) => row.type === "public").length;
  // A failed subnet means the API removed the VPC again; say so, since the error names only the subnet.
  const failedSubnet = create.error instanceof ApiError && create.error.code.startsWith("SUBNET_");

  return (
    <form onSubmit={submit} className="stack">
      <PageHeader
        crumbs={[
          { label: projectName, to: projectPath(projectId) },
          { label: t.navVPCs, to: projectPath(projectId, "vpcs") },
          { label: t.vpcCreate },
        ]}
        title={t.vpcCreate}
        subtitle={t.vpcCreateSubtitle}
      />
      {!networking && <NetworkingOffNotice />}
      <div className="create-layout">
        <div className="stack">
          <Card title={t.vpcCreateBasics}>
            <div className="form-grid">
              <Field label={t.vpcNameLabel} hint={t.vpcNameHint} error={nameError}>
                {(id) => (
                  <Input id={id} value={name} placeholder={t.vpcNamePlaceholder} onChange={(event) => setName(event.target.value)} required autoFocus />
                )}
              </Field>
              <Field label={t.vpcCidrLabel} hint={t.vpcCidrFullHint} error={cidrError}>
                {(id) => <Input id={id} value={cidr} placeholder={t.vpcCidrPlaceholder} onChange={(event) => setCidr(event.target.value)} required />}
              </Field>
            </div>
          </Card>

          <Card
            title={t.vpcSubnets}
            description={t.vpcCreateSubnetsHint}
            actions={
              <Button size="sm" icon={Plus} onClick={addRow}>
                {t.subnetAdd}
              </Button>
            }
          >
            <div className="stack">
              {rows.length > 0 && (
                <div className="subnet-rows">
                  <span className="subnet-rows-head">{t.subnetName}</span>
                  <span className="subnet-rows-head">{t.vpcCidr}</span>
                  <span className="subnet-rows-head">{t.subnetType}</span>
                  <span />
                  {rows.map((row, index) => {
                    const n = { n: index + 1 };
                    return (
                      <div className="subnet-row" key={row.key}>
                        <div className="subnet-cell">
                          <Input aria-label={fill(t.subnetRowName, n)} value={row.name} onChange={(event) => update(row.key, { name: event.target.value })} />
                          {rowErrors[index].name && <span className="field-error">{rowErrors[index].name}</span>}
                        </div>
                        <div className="subnet-cell">
                          <Input aria-label={fill(t.subnetRowCidr, n)} value={row.cidr} onChange={(event) => update(row.key, { cidr: event.target.value })} />
                          {rowErrors[index].cidr && <span className="field-error">{rowErrors[index].cidr}</span>}
                        </div>
                        <div className="subnet-cell">
                          <Segmented
                            label={fill(t.subnetRowType, n)}
                            name={`subnet-type-${row.key}`}
                            value={row.type}
                            onChange={(type) => update(row.key, { type })}
                            options={[
                              { value: "public", label: t.subnetPublic, disabled: !publicAllowed, title: publicAllowed ? undefined : t.publicOffTitle },
                              { value: "private", label: t.subnetPrivate },
                            ]}
                          />
                          {rowErrors[index].type && <span className="field-error">{rowErrors[index].type}</span>}
                        </div>
                        <IconButton
                          icon={Trash2}
                          label={fill(t.subnetRowRemove, n)}
                          onClick={() => setRows((current) => current.filter((item) => item.key !== row.key))}
                        />
                      </div>
                    );
                  })}
                </div>
              )}
              {rows.length === 0 && (
                <Alert tone="warning" title={t.vpcNoSubnetsTitle}>
                  {t.vpcNoSubnets}
                </Alert>
              )}
              {publicAllowed ? (
                <Alert tone="info" title={t.vpcTypesTitle}>
                  {t.vpcTypesNote}
                </Alert>
              ) : (
                <Alert tone="warning" title={t.publicOffTitle}>
                  {t.publicOff}
                </Alert>
              )}
            </div>
          </Card>
        </div>

        <div className="create-summary">
          <Card title={t.createSummary}>
            <div className="stack">
              <DescriptionList
                items={[
                  { label: t.name, value: name.trim() || t.createNotChosen },
                  { label: t.vpcCidr, value: cidr.trim() || t.createNotChosen },
                  {
                    label: t.vpcSubnets,
                    value: rows.length
                      ? fill(t.vpcSubnetCount, { n: rows.length, pub: publicCount, priv: rows.length - publicCount })
                      : t.none,
                  },
                  { label: t.vpcEgress, value: publicCount > 0 ? t.vpcEgressNat : t.none },
                ]}
              />
              {block && name.trim() !== "" && <p className="small field-error">{block}</p>}
              {create.isError && (
                <Alert tone="error">
                  {errorText(create.error)}
                  {failedSubnet && ` ${t.vpcNotCreated}`}
                </Alert>
              )}
              <Button type="submit" variant="primary" icon={Plus} disabled={Boolean(block)} loading={create.isPending}>
                {t.vpcCreate}
              </Button>
              <Button variant="ghost" onClick={() => navigate(projectPath(projectId, "vpcs"))}>
                {t.cancel}
              </Button>
              <p className="muted small">{t.vpcRollbackNote}</p>
            </div>
          </Card>
        </div>
      </div>
    </form>
  );
}

function checkVpcCidr(text: string, vpc: Range | undefined, t: Messages): string | undefined {
  if (text.trim() === "") {
    return undefined;
  }
  if (!vpc) {
    return t.checkCidrFormat;
  }
  if (vpc.bits < 16 || vpc.bits > 28 || !privateRanges.some((range) => contains(range, vpc))) {
    return t.checkCidrSize;
  }
  return undefined;
}

// checkSubnet finds what the API would refuse in one row: the same checks as POST /networks makes before
// it creates anything.
function checkSubnet(
  row: SubnetRow,
  index: number,
  rows: SubnetRow[],
  ranges: Array<Range | undefined>,
  vpc: Range | undefined,
  publicAllowed: boolean,
  t: Messages,
) {
  const errors: { name?: string; cidr?: string; type?: string } = {};
  if (row.type === "public" && !publicAllowed) {
    errors.type = t.checkPublicOff;
  }
  const name = row.name.trim();
  if (name === "") {
    errors.name = t.checkNameRequired;
  } else if (!namePattern.test(name)) {
    errors.name = t.checkNameRule;
  } else if (rows.some((other, j) => j !== index && other.name.trim().toLowerCase() === name.toLowerCase())) {
    errors.name = t.checkNameDuplicate;
  }
  const range = ranges[index];
  if (!range) {
    errors.cidr = t.checkCidrFormat;
  } else if (range.bits > 28) {
    errors.cidr = t.checkSubnetSize;
  } else if (vpc && !contains(vpc, range)) {
    errors.cidr = t.checkOutsideVpc;
  } else if (ranges.some((other, j) => j !== index && other && overlaps(other, range))) {
    errors.cidr = t.checkOverlap;
  }
  return errors;
}
