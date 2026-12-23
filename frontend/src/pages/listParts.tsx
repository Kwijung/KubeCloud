import { useState } from "react";
import { fill } from "../format";
import { useI18n } from "../i18n";
import { Alert, Button, Modal } from "../ui";

export type DeletePick = {
  id: string;
  name: string;
  detail?: string;
  skip?: string; // why this pick is not deleted
};

export type DeleteFailure = { pick: DeletePick; error: unknown };

// BulkDeleteDialog lists the checked rows, says which are skipped and why, and deletes the rest together.
// The list is fixed when the dialog opens, so a refresh behind it does not change what the user confirms.
// onDone gets the deletes that failed; the dialog stays open while they run.
export function BulkDeleteDialog({
  noun,
  message,
  picks: initialPicks,
  skipTitle,
  skipBody,
  remove,
  onDone,
  onClose,
}: {
  noun: string; // what is deleted, as in "VPC 2개 삭제"
  message: string;
  picks: DeletePick[];
  skipTitle?: string;
  skipBody?: string;
  remove: (pick: DeletePick) => Promise<unknown>;
  onDone: (failures: DeleteFailure[]) => void;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const [running, setRunning] = useState(false);
  const [picks] = useState(initialPicks);
  const deletable = picks.filter((pick) => !pick.skip);

  async function run() {
    setRunning(true);
    const results = await Promise.allSettled(deletable.map((pick) => remove(pick)));
    const failures = results.flatMap((result, index) =>
      result.status === "rejected" ? [{ pick: deletable[index], error: result.reason }] : [],
    );
    setRunning(false);
    onDone(failures);
  }

  return (
    <Modal
      title={picks.length > 1 ? fill(t.bulkDeleteTitleMany, { noun, n: picks.length }) : fill(t.bulkDeleteTitle, { noun })}
      onClose={() => {
        if (!running) {
          onClose();
        }
      }}
      footer={
        <>
          <Button onClick={onClose} disabled={running}>
            {t.cancel}
          </Button>
          <Button variant="danger" disabled={deletable.length === 0} loading={running} onClick={run}>
            {deletable.length > 0 ? fill(t.bulkDeleteConfirm, { n: deletable.length }) : t.bulkDeleteNothing}
          </Button>
        </>
      }
    >
      <div className="stack">
        <p style={{ margin: 0 }}>{message}</p>
        <ul className="pick-list">
          {picks.map((pick) => (
            <li key={pick.id} className={pick.skip ? "is-skipped" : undefined}>
              <span className="cell-main">
                <strong>{pick.name}</strong>
                {pick.detail && <span className="cell-sub">{pick.detail}</span>}
              </span>
              <span className="pick-verdict">{pick.skip ? fill(t.bulkDeleteSkip, { reason: pick.skip }) : t.delete}</span>
            </li>
          ))}
        </ul>
        {skipTitle && deletable.length < picks.length && (
          <Alert tone="warning" title={skipTitle}>
            {skipBody}
          </Alert>
        )}
      </div>
    </Modal>
  );
}

// deleteFailureText says which deletes failed and why the first one did.
export function useDeleteFailureText() {
  const { t, errorText } = useI18n();
  return (failures: DeleteFailure[]) =>
    failures.length === 0
      ? ""
      : fill(t.bulkDeleteFailed, {
          n: failures.length,
          names: failures.map((failure) => failure.pick.name).join(", "),
          reason: errorText(failures[0].error),
        });
}
