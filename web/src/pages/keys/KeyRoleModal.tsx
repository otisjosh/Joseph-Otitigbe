import { useId, useState, type FormEvent } from 'react';
import type { APIKeyMetadata, RoleName } from '../../api/types';
import { Modal } from '../../components/Modal';
import { errorMessage, errorRequestId } from '../../lib/errors';

export function KeyRoleModal({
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
  onSubmit: (role: RoleName) => void;
}) {
  const formId = useId();
  const [role, setRole] = useState<RoleName>(keyMetadata.role);

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    onSubmit(role);
  };

  return (
    <Modal
      title="Change API key role"
      description={`${keyMetadata.name} (#${keyMetadata.id})`}
      onClose={onClose}
      footer={
        <>
          <button type="button" className="button button-secondary" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button type="submit" form={formId} className="button button-primary" disabled={busy}>
            {busy ? 'Saving…' : 'Save role'}
          </button>
        </>
      }
    >
      <form id={formId} className="stack" onSubmit={submit}>
        <label className="field">
          <span>Role</span>
          <select value={role} onChange={(event) => setRole(event.target.value as RoleName)}>
            <option value="reader">Reader — read records</option>
            <option value="writer">Writer — read and create records</option>
            <option value="admin">Admin — manage records, keys, and webhooks</option>
          </select>
        </label>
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
