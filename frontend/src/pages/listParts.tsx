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
  verb,
  message,
  picks: initialPicks,
  skipTitle,
  skipBody,
  notice,
  remove,
  onDone,
  onClose,
}: {
  noun: string; // what is deleted, as in "VPC 2개 삭제"
  verb?: string; // what the dialog does, when it is not a delete
  message: string;
  picks: DeletePick[];
  skipTitle?: string;
  skipBody?: string;
  notice?: string; // something the user should know before deleting, shown as a note
  remove: (pick: DeletePick) => Promise<unknown>;
  onDone: (failures: DeleteFailure[]) => void;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const act = verb ?? t.delete;
  const [running, setRunning] = useState(false);
  const [picks] = useState(initialPicks);
  const deletable = picks.filter((pick) => !pick.skip);

  async function run() {
    setRunning(true);
    let left = deletable;
    let failures: DeleteFailure[] = [];
    // One pick may only go after another, such as a group that rules of another point to: try the ones that
    // failed again as long as some succeed.
    for (let before = left.length + 1; left.length > 0 && left.length < before; ) {
      before = left.length;
      const results = await Promise.allSettled(left.map((pick) => remove(pick)));
      failures = results.flatMap((result, index) => (result.status === "rejected" ? [{ pick: left[index], error: result.reason }] : []));
      left = failures.map((failure) => failure.pick);
    }
    setRunning(false);
    onDone(failures);
  }

  return (
    <Modal
      title={picks.length > 1 ? fill(t.bulkDeleteTitleMany, { noun, verb: act, n: picks.length }) : fill(t.bulkDeleteTitle, { noun, verb: act })}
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
            {deletable.length > 0 ? fill(t.bulkDeleteConfirm, { n: deletable.length, verb: act }) : fill(t.bulkDeleteNothing, { verb: act.toLowerCase() })}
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
              <span className="pick-verdict">{pick.skip ? fill(t.bulkDeleteSkip, { reason: pick.skip }) : act}</span>
            </li>
          ))}
        </ul>
        {notice && <Alert tone="info">{notice}</Alert>}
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
export function useDeleteFailureText(verb?: string) {
  const { t, errorText } = useI18n();
  return (failures: DeleteFailure[]) =>
    failures.length === 0
      ? ""
      : fill(t.bulkDeleteFailed, {
          verb: (verb ?? t.delete).toLowerCase(),
          n: failures.length,
          names: failures.map((failure) => failure.pick.name).join(", "),
          reason: errorText(failures[0].error),
        });
}
