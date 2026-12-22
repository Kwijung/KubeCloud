import { useQuery } from "@tanstack/react-query";
import { RefreshCw } from "lucide-react";
import { api } from "../../api";
import { keys } from "../../app/queries";
import { statusTone, useI18n } from "../../i18n";
import { Alert, Badge, Button, Card, Empty, PageHeader, Spinner } from "../../ui";

export function Cluster() {
  const { t, statusText, errorText } = useI18n();
  const preflight = useQuery({ queryKey: keys.preflight, queryFn: api.preflight, refetchInterval: 15000 });

  return (
    <>
      <PageHeader
        title={t.adminClusterTitle}
        subtitle={t.adminClusterSubtitle}
        badge={
          preflight.data && (
            <Badge tone={statusTone(preflight.data.status)} dot>
              {statusText(preflight.data.status)}
            </Badge>
          )
        }
        actions={
          <Button icon={RefreshCw} loading={preflight.isFetching} onClick={() => preflight.refetch()}>
            {t.adminRecheck}
          </Button>
        }
      />

      <Card title={t.adminChecks} description={t.adminChecksDesc} flush>
        {preflight.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : preflight.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(preflight.error)}</Alert>
          </div>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th>{t.adminCheckItem}</th>
                  <th>{t.status}</th>
                  <th>{t.adminCheckValue}</th>
                </tr>
              </thead>
              <tbody>
                {(preflight.data?.checks ?? []).map((check) => (
                  <tr key={check.name}>
                    <td className="mono">{check.name}</td>
                    <td>
                      <Badge tone={statusTone(check.status)} dot>
                        {statusText(check.status)}
                      </Badge>
                    </td>
                    <td className="muted" style={{ overflowWrap: "anywhere" }}>
                      {check.message}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

    </>
  );
}
