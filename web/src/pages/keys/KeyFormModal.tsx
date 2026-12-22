import { useId, useState, type FormEvent } from 'react';
import type { APIKeyInput, RoleName } from '../../api/types';
import { Modal } from '../../components/Modal';
import { errorMessage, errorRequestId } from '../../lib/errors';
import { fromDateTimeLocal } from '../../lib/format';

export function KeyFormModal({
  busy,
  error,
  onClose,
  onSubmit,
}: {
  busy: boolean;
  error: unknown;
  onClose: () => void;
  onSubmit: (input: APIKeyInput) => void;
}) {
  const formId = useId();
  const [name, setName] = useState('');
  const [role, setRole] = useState<RoleName>('reader');
  const [expiresAt, setExpiresAt] = useState('');
  const [validation, setValidation] = useState<string | null>(null);

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const trimmedName = name.trim();
    if (trimmedName === '') {
      setValidation('Enter a name for this key.');
      return;
    }
    const expiry = fromDateTimeLocal(expiresAt);
    if (expiresAt !== '' && expiry === null) {
      setValidation('Enter a valid expiry timestamp.');
      return;
    }
    setValidation(null);
    onSubmit({ name: trimmedName, role, expires_at: expiry });
  };

  return (
    <Modal
      title="Create API key"
      description="Provision a key through the Atlas API. The secret is returned once."
      onClose={onClose}
      footer={
        <>
          <button type="button" className="button button-secondary" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button type="submit" form={formId} className="button button-primary" disabled={busy}>
            {busy ? 'Creating…' : 'Create key'}
          </button>
        </>
      }
    >
      <form id={formId} className="stack" onSubmit={submit} noValidate>
        <label className="field">
          <span>Key name</span>
          <input value={name} onChange={(event) => setName(event.target.value)} maxLength={100} required autoFocus />
        </label>
        <label className="field">
          <span>Role</span>
          <select value={role} onChange={(event) => setRole(event.target.value as RoleName)}>
            <option value="reader">Reader — read records</option>
            <option value="writer">Writer — read and create records</option>
            <option value="admin">Admin — manage records, keys, and webhooks</option>
          </select>
        </label>
        <label className="field">
          <span>Expiry (optional)</span>
          <input type="datetime-local" value={expiresAt} onChange={(event) => setExpiresAt(event.target.value)} />
        </label>
        <p className="hint">Leave expiry blank for a non-expiring key. Prefer a short expiry for automation.</p>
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
