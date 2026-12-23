import { useMutation, useQueryClient } from "@tanstack/react-query";
import type { FormEvent } from "react";
import { useEffect, useState } from "react";
import type { Network, Subnet } from "../api";
import { api } from "../api";
import { keys, usePublicSubnets } from "../app/queries";
import { nextFreeBlock, parseCidr } from "../cidr";
import { fill } from "../format";
import { statusTone, useI18n } from "../i18n";
import { Alert, Badge, Button, Field, Input, Modal, Segmented, Select } from "../ui";

// suggestCidr is the next /24 of the VPC that none of its subnets uses yet.
function suggestCidr(network: Network | undefined, subnets: Subnet[]) {
  return nextFreeBlock(parseCidr(network?.cidr ?? ""), subnets.map((subnet) => parseCidr(subnet.cidr)));
}

// SubnetAddDialog adds a subnet to one of networks. From the VPC detail the VPC is given; from the subnet list
// (pickNetwork) the user picks it first, even when there is only one, and the CIDR suggestion follows the pick.
export function SubnetAddDialog({
  projectId,
  networks,
  initialNetworkId,
  subnetsOf,
  pickNetwork = false,
  onClose,
}: {
  projectId: string;
  networks: Network[];
  initialNetworkId: string;
  subnetsOf: (networkId: string) => Subnet[];
  pickNetwork?: boolean;
  onClose: () => void;
}) {
  const { t, errorText } = useI18n();
  const queryClient = useQueryClient();
  const [networkId, setNetworkId] = useState(initialNetworkId);
  const network = networks.find((candidate) => candidate.id === networkId);
  const [name, setName] = useState("");
  const [cidr, setCidr] = useState(() => suggestCidr(network, subnetsOf(networkId)));
  const [type, setType] = useState<"private" | "public">("private");
  const publicAllowed = usePublicSubnets();
  useEffect(() => {
    if (!publicAllowed) {
      setType("private");
    }
  }, [publicAllowed]);
  const create = useMutation({
    mutationFn: () => api.createSubnet(projectId, networkId, { name: name.trim(), cidr: cidr.trim(), type }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: keys.subnets(projectId, networkId) });
      onClose();
    },
  });
  const valid = network !== undefined && name.trim() !== "" && cidr.trim() !== "";

  function changeNetwork(id: string) {
    setNetworkId(id);
    setCidr(suggestCidr(networks.find((candidate) => candidate.id === id), subnetsOf(id)));
    create.reset();
  }

  function submit(event: FormEvent) {
    event.preventDefault();
    if (valid && !create.isPending) {
      create.mutate();
    }
  }

  return (
    <Modal
      title={t.subnetAdd}
      onClose={() => {
        // Closing while saving would let the save's success close a dialog opened again.
        if (!create.isPending) {
          onClose();
        }
      }}
      footer={
        <>
          <Button onClick={onClose} disabled={create.isPending}>
            {t.cancel}
          </Button>
          <Button type="submit" form="subnet-form" variant="primary" disabled={!valid} loading={create.isPending}>
            {t.subnetAdd}
          </Button>
        </>
      }
    >
      <form id="subnet-form" onSubmit={submit} className="stack">
        {/* Nothing changes while saving: switching the VPC would drop the save in flight. */}
        <fieldset className="stack fieldset-plain" disabled={create.isPending}>
        {pickNetwork && (
          <Field
            label={t.navVPCs}
            hint={network ? fill(t.subnetVpcHint, { cidr: network.cidr || "-", n: subnetsOf(networkId).length }) : undefined}
          >
            {(id) => (
              <Select id={id} value={networkId} onChange={(event) => changeNetwork(event.target.value)}>
                {networks.map((candidate) => (
                  <option key={candidate.id} value={candidate.id}>
                    {candidate.name}
                  </option>
                ))}
              </Select>
            )}
          </Field>
        )}
        <Field label={t.subnetName}>
          {(id) => <Input id={id} value={name} placeholder="pub" onChange={(event) => setName(event.target.value)} />}
        </Field>
        <Field label={t.vpcCidr} hint={network?.cidr ? fill(t.subnetWithin, { cidr: network.cidr }) : undefined}>
          {(id) => <Input id={id} value={cidr} placeholder="10.40.1.0/24" onChange={(event) => setCidr(event.target.value)} />}
        </Field>
        <div className="field">
          <span className="field-label">{t.subnetType}</span>
          <Segmented
            label={t.subnetType}
            name="subnet-type"
            value={type}
            onChange={setType}
            options={[
              { value: "public", label: t.subnetPublic, disabled: !publicAllowed, title: publicAllowed ? undefined : t.publicOffTitle },
              { value: "private", label: t.subnetPrivate },
            ]}
          />
          <span className="field-hint">{!publicAllowed ? t.publicOff : type === "public" ? t.subnetPublicHint : t.subnetPrivateHint}</span>
        </div>
        </fieldset>
        {create.isError && <Alert tone="error">{errorText(create.error)}</Alert>}
      </form>
    </Modal>
  );
}

// NetworkStatus shows a VPC's or subnet's state in the cluster, with kube-ovn's reason when it failed.
export function NetworkStatus({ status, message }: { status: string; message?: string }) {
  const { statusText } = useI18n();
  return (
    <span className="stack-xs">
      <Badge tone={statusTone(status)} dot title={message}>
        {statusText(status)}
      </Badge>
      {message && <span className="muted small">{message}</span>}
    </span>
  );
}
