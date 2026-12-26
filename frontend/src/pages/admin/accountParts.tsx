import { Check, Copy } from "lucide-react";
import { useState } from "react";
import { copyText } from "../../app/clipboard";
import { useI18n } from "../../i18n";
import { Alert, Button, Modal } from "../../ui";

// CheckList picks some of a few named things.
export function CheckList({
  label,
  options,
  picked,
  onChange,
  empty,
}: {
  label: string;
  options: Array<{ id: string; name: string }>;
  picked: string[];
  onChange: (picked: string[]) => void;
  empty: string;
}) {
  return (
    <fieldset className="field check-field">
      <legend>{label}</legend>
      {options.length === 0 ? (
        <span className="muted">{empty}</span>
      ) : (
        <div className="check-list">
          {options.map((option) => (
            <label key={option.id} className="check">
              <input
                type="checkbox"
                checked={picked.includes(option.id)}
                onChange={(event) => onChange(event.target.checked ? [...picked, option.id] : picked.filter((id) => id !== option.id))}
              />
              <span>{option.name}</span>
              <span className="muted small mono">{option.id}</span>
            </label>
          ))}
        </div>
      )}
    </fieldset>
  );
}

// TemporaryPassword shows a password the API gives only once, so only its own button closes it.
export function TemporaryPassword({ name, id, password, onClose }: { name: string; id: string; password: string; onClose: () => void }) {
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);
  return (
    <Modal
      title={t.temporaryPassword}
      persistent
      onClose={onClose}
      footer={
        <Button variant="primary" onClick={onClose}>
          {t.close}
        </Button>
      }
    >
      <div className="stack">
        <p style={{ margin: 0 }}>
          <strong>{name}</strong> <span className="muted mono">{id}</span>
        </p>
        <div className="row secret">
          <code data-testid="temporary-password">{password}</code>
          <Button size="sm" icon={copied ? Check : Copy} onClick={() => void copyText(password).then(setCopied)}>
            {copied ? t.copied : t.copy}
          </Button>
        </div>
        <Alert tone="warning">{t.temporaryPasswordOnce}</Alert>
      </div>
    </Modal>
  );
}
