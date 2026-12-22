import { useId, useState, type FormEvent } from 'react';
import type { WebhookEndpoint, WebhookEndpointInput, WebhookEndpointUpdate, WebhookEventType } from '../../api/types';
import { webhookEventTypes } from '../../api/types';
import { Modal } from '../../components/Modal';
import { errorMessage, errorRequestId } from '../../lib/errors';

export function WebhookFormModal({
  endpoint,
  busy,
  error,
  onClose,
  onSubmit,
}: {
  endpoint?: WebhookEndpoint;
  busy: boolean;
  error: unknown;
  onClose: () => void;
  onSubmit: (input: WebhookEndpointInput | WebhookEndpointUpdate) => void;
}) {
  const formId = useId();
  const [name, setName] = useState(endpoint?.name ?? '');
  const [url, setURL] = useState(endpoint?.url ?? '');
  const [eventTypes, setEventTypes] = useState<WebhookEventType[]>(endpoint?.event_types ?? ['record.created']);
  const [active, setActive] = useState(endpoint?.active ?? true);
  const [validation, setValidation] = useState<string | null>(null);

  const toggleEventType = (eventType: WebhookEventType, checked: boolean) => {
    setEventTypes((current) => checked ? [...current, eventType] : current.filter((value) => value !== eventType));
  };

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const trimmedName = name.trim();
    const trimmedURL = url.trim();
    if (trimmedName === '' || trimmedURL === '') {
      setValidation('Name and URL are required.');
      return;
    }
    try {
      const parsed = new URL(trimmedURL);
      if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
        throw new Error('unsupported protocol');
      }
    } catch {
      setValidation('Enter a public HTTP or HTTPS URL.');
      return;
    }
    if (eventTypes.length === 0) {
      setValidation('Select at least one event type.');
      return;
    }
    setValidation(null);
    const input: WebhookEndpointInput | WebhookEndpointUpdate = { name: trimmedName, url: trimmedURL, event_types: eventTypes };
    if (endpoint) {
      onSubmit({ ...input, active });
    } else {
      onSubmit(input);
    }
  };

  return (
    <Modal
      title={endpoint ? 'Edit webhook endpoint' : 'Create webhook endpoint'}
      description={endpoint ? `${endpoint.name} (#${endpoint.id})` : 'Atlas validates the destination and returns a signing secret once.'}
      onClose={onClose}
      footer={
        <>
          <button type="button" className="button button-secondary" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button type="submit" form={formId} className="button button-primary" disabled={busy}>
            {busy ? 'Saving…' : endpoint ? 'Save changes' : 'Create endpoint'}
          </button>
        </>
      }
    >
      <form id={formId} className="stack" onSubmit={submit} noValidate>
        <label className="field">
          <span>Name</span>
          <input value={name} onChange={(event) => setName(event.target.value)} maxLength={100} required autoFocus />
        </label>
        <label className="field">
          <span>Destination URL</span>
          <input type="url" value={url} onChange={(event) => setURL(event.target.value)} placeholder="https://example.com/hooks/atlas" required />
        </label>
        <fieldset className="field fieldset">
          <legend>Events</legend>
          {webhookEventTypes.map((eventType) => (
            <label key={eventType} className="checkbox-field">
              <input
                type="checkbox"
                checked={eventTypes.includes(eventType)}
                onChange={(event) => toggleEventType(eventType, event.target.checked)}
              />
              <span>{eventType}</span>
            </label>
          ))}
        </fieldset>
        {endpoint ? (
          <label className="checkbox-field">
            <input type="checkbox" checked={active} onChange={(event) => setActive(event.target.checked)} />
            <span>Endpoint active</span>
          </label>
        ) : null}
        <p className="hint">Private, loopback, and link-local destinations are rejected by Atlas.</p>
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
