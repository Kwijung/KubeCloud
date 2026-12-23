import { useI18n } from "../i18n";
import { Alert } from "../ui";

// NetworkingOffNotice explains, on the network pages, why VPCs and subnets cannot be made on this cluster.
export function NetworkingOffNotice() {
  const { t } = useI18n();
  return (
    <Alert tone="warning" title={t.networkingOffTitle}>
      {t.networkingOff}
    </Alert>
  );
}
