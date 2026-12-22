import { useId, useState, type FormEvent } from 'react';
import type { Record, RecordInput } from '../../api/types';
import { Modal } from '../../components/Modal';
import { errorMessage, errorRequestId } from '../../lib/errors';
import { idempotencyKey } from '../../lib/format';

export function RecordFormModal({
  record,
  busy,
  error,
  onClose,
  onSubmit,
}: {
  record?: Record;
  busy: boolean;
  error: unknown;
  onClose: () => void;
  onSubmit: (input: RecordInput, key: string) => void;
}) {
  const formId = useId();
  const [requestKey] = useState(idempotencyKey);
  const [name, setName] = useState(record?.name ?? '');
  const [email, setEmail] = useState(record?.email ?? '');
  const [validation, setValidation] = useState<string | null>(null);

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const trimmedName = name.trim();
    const trimmedEmail = email.trim();
    if (trimmedName === '' || trimmedEmail === '') {
      setValidation('Name and email are required.');
      return;
    }
    if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(trimmedEmail)) {
      setValidation('Enter a valid email address.');
      return;
    }
    setValidation(null);
    onSubmit({ name: trimmedName, email: trimmedEmail }, requestKey);
  };

  return (
    <Modal
      title={record ? 'Edit record' : 'Create record'}
      description={record ? `Record #${record.id}` : 'Create a record through the Atlas API.'}
      onClose={onClose}
      footer={
        <>
          <button type="button" className="button button-secondary" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button type="submit" form={formId} className="button button-primary" disabled={busy}>
            {busy ? 'Saving…' : record ? 'Save changes' : 'Create record'}
          </button>
        </>
      }
    >
      <form id={formId} className="stack" onSubmit={submit} noValidate>
        <label className="field">
          <span>Name</span>
          <input
            value={name}
            onChange={(event) => setName(event.target.value)}
            autoComplete="name"
            maxLength={200}
            required
          />
        </label>
        <label className="field">
          <span>Email</span>
          <input
            type="email"
            value={email}
            onChange={(event) => setEmail(event.target.value)}
            autoComplete="email"
            maxLength={320}
            required
          />
        </label>
        {validation ? <p className="field-error" role="alert">{validation}</p> : null}
        {error ? (
          <p className="field-error" role="alert">
            {errorMessage(error)}
            {errorRequestId(error) ? <span className="muted"> Request ID: {errorRequestId(error)}</span> : null}
          </p>
        ) : null}
      </form>
    </Modal>
  );
}
