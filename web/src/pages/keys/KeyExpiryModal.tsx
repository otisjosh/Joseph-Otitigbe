import { useId, useState, type FormEvent } from 'react';
import type { APIKeyMetadata } from '../../api/types';
import { Modal } from '../../components/Modal';
import { errorMessage, errorRequestId } from '../../lib/errors';
import { fromDateTimeLocal, toDateTimeLocal } from '../../lib/format';

export function KeyExpiryModal({
  keyMetadata,
  busy,
  error,
  onClose,
  onSubmit,
}: {
  keyMetadata: APIKeyMetadata;
  busy: boolean;
  error: unknown;
  onClose: () => void;
  onSubmit: (expiresAt: string | null) => void;
}) {
  const formId = useId();
  const [expiresAt, setExpiresAt] = useState(toDateTimeLocal(keyMetadata.expires_at));
  const [clearExpiry, setClearExpiry] = useState(false);
  const [validation, setValidation] = useState<string | null>(null);

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (clearExpiry) {
      onSubmit(null);
      return;
    }
    if (expiresAt.trim() === '') {
      setValidation('Choose an expiry or clear the existing expiry.');
      return;
    }
    const value = fromDateTimeLocal(expiresAt);
    if (value === null) {
      setValidation('Enter a valid expiry timestamp.');
      return;
    }
    setValidation(null);
    onSubmit(value);
  };

  return (
    <Modal
      title="Update API key expiry"
      description={`${keyMetadata.name} (#${keyMetadata.id})`}
      onClose={onClose}
      footer={
        <>
          <button type="button" className="button button-secondary" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button type="submit" form={formId} className="button button-primary" disabled={busy}>
            {busy ? 'Saving…' : 'Save expiry'}
          </button>
        </>
      }
    >
      <form id={formId} className="stack" onSubmit={submit} noValidate>
        <label className="field">
          <span>Expiry</span>
          <input
            type="datetime-local"
            value={expiresAt}
            onChange={(event) => setExpiresAt(event.target.value)}
            disabled={clearExpiry}
          />
        </label>
        <label className="checkbox-field">
          <input type="checkbox" checked={clearExpiry} onChange={(event) => setClearExpiry(event.target.checked)} />
          <span>Remove the expiry</span>
        </label>
        {validation ? <p className="field-error" role="alert">{validation}</p> : null}
        {error ? (
          <p className="field-error" role="alert">
            {errorMessage(error)}
            {errorRequestId(error) ? ` Request ID: ${errorRequestId(error)}` : ''}
          </p>
        ) : null}
      </form>
    </Modal>
  );
}
