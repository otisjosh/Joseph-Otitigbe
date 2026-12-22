import { useEffect, useState } from 'react';
import { Modal } from './Modal';

export function SecretDialog({
  title,
  secret,
  description,
  onClose,
}: {
  title: string;
  secret: string;
  description: string;
  onClose: () => void;
}) {
  const [copyState, setCopyState] = useState<'idle' | 'copied' | 'failed'>('idle');

  useEffect(() => {
    if (copyState === 'idle') {
      return;
    }
    const timer = window.setTimeout(() => setCopyState('idle'), 2000);
    return () => window.clearTimeout(timer);
  }, [copyState]);

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(secret);
      setCopyState('copied');
    } catch {
      setCopyState('failed');
    }
  };

  return (
    <Modal
      title={title}
      description={description}
      onClose={onClose}
      footer={
        <>
          <button type="button" className="button button-secondary" onClick={onClose}>
            Close
          </button>
          <button type="button" className="button button-primary" onClick={copy}>
            {copyState === 'copied' ? 'Copied' : 'Copy secret'}
          </button>
        </>
      }
    >
      <p className="warning-text">
        This value is shown once. Atlas Admin does not store it, and it cannot be retrieved later.
      </p>
      <code className="secret-value" data-testid="secret-value">{secret}</code>
      {copyState === 'failed' ? (
        <p className="field-error" role="alert">Copy failed. Select the value and copy it manually.</p>
      ) : null}
    </Modal>
  );
}
