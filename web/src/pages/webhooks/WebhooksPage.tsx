import { useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import type {
  WebhookEndpoint,
  WebhookEndpointInput,
  WebhookEndpointUpdate,
} from '../../api/types';
import { queryKeys } from '../../api/queryKeys';
import { useApi } from '../../auth/useAuth';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { SecretDialog } from '../../components/SecretDialog';
import { EmptyState, ErrorState, LoadingState, Notice } from '../../components/States';
import { errorMessage, errorRequestId } from '../../lib/errors';
import { formatDate } from '../../lib/format';
import { WebhookFormModal } from './WebhookFormModal';

interface SecretState {
  title: string;
  secret: string;
  description: string;
}

export function WebhooksPage() {
  const api = useApi();
  const queryClient = useQueryClient();
  const [creating, setCreating] = useState(false);
  const [createBusy, setCreateBusy] = useState(false);
  const [createError, setCreateError] = useState<unknown>(null);
  const [editing, setEditing] = useState<WebhookEndpoint | null>(null);
  const [rotating, setRotating] = useState<WebhookEndpoint | null>(null);
  const [rotateBusy, setRotateBusy] = useState(false);
  const [rotateError, setRotateError] = useState<unknown>(null);
  const [deactivating, setDeactivating] = useState<WebhookEndpoint | null>(null);
  const [secretDialog, setSecretDialog] = useState<SecretState | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    if (notice === null) {
      return;
    }
    const timer = window.setTimeout(() => setNotice(null), 4000);
    return () => window.clearTimeout(timer);
  }, [notice]);

  const webhooksQuery = useQuery({
    queryKey: queryKeys.webhooks(),
    queryFn: () => api.listWebhooks(),
  });
  const editMutation = useMutation({
    mutationFn: ({ id, input }: { id: number; input: WebhookEndpointUpdate }) => api.updateWebhook(id, input),
    onSuccess: () => {
      setEditing(null);
      setNotice('Webhook endpoint updated.');
      void queryClient.invalidateQueries({ queryKey: ['webhooks'] });
    },
  });
  const deactivateMutation = useMutation({
    mutationFn: (id: number) => api.deactivateWebhook(id),
    onSuccess: () => {
      setDeactivating(null);
      setNotice('Webhook endpoint deactivated.');
      void queryClient.invalidateQueries({ queryKey: ['webhooks'] });
    },
  });

  const createWebhook = async (input: WebhookEndpointInput) => {
    setCreateBusy(true);
    setCreateError(null);
    try {
      const provisioned = await api.createWebhook(input);
      setCreating(false);
      setSecretDialog({
        title: 'Webhook endpoint created',
        secret: provisioned.secret,
        description: `Store the signing secret for ${provisioned.name} now. Atlas returns it only once and does not retain it for display.`,
      });
      setNotice('Webhook endpoint created.');
      void queryClient.invalidateQueries({ queryKey: ['webhooks'] });
    } catch (error) {
      setCreateError(error);
    } finally {
      setCreateBusy(false);
    }
  };

  const rotateSecret = async () => {
    if (rotating === null) {
      return;
    }
    setRotateBusy(true);
    setRotateError(null);
    try {
      const provisioned = await api.rotateWebhookSecret(rotating.id);
      setRotating(null);
      setSecretDialog({
        title: 'Webhook secret rotated',
        secret: provisioned.secret,
        description: `The previous signing secret for ${provisioned.name} is no longer valid. Store the replacement now; it is shown only once.`,
      });
      setNotice('Webhook secret rotated.');
      void queryClient.invalidateQueries({ queryKey: ['webhooks'] });
    } catch (error) {
      setRotateError(error);
    } finally {
      setRotateBusy(false);
    }
  };

  return (
    <section className="page">
      <div className="page-header">
        <div>
          <p className="eyebrow">Integrations</p>
          <h1>Webhooks</h1>
          <p className="muted">Endpoint lifecycle and delivery operations.</p>
        </div>
        <button type="button" className="button button-primary" onClick={() => {
          setCreateError(null);
          setCreating(true);
        }}>
          Create endpoint
        </button>
      </div>

      {notice ? <Notice tone="success" onDismiss={() => setNotice(null)}>{notice}</Notice> : null}

      {webhooksQuery.isPending ? <LoadingState label="Loading webhook endpoints…" /> : null}
      {webhooksQuery.isError && !webhooksQuery.data ? <ErrorState error={webhooksQuery.error} onRetry={() => void webhooksQuery.refetch()} /> : null}
      {webhooksQuery.data && webhooksQuery.data.webhooks.length === 0 ? (
        <EmptyState
          title="No webhook endpoints"
          action={<button type="button" className="button button-primary" onClick={() => setCreating(true)}>Create an endpoint</button>}
        >
          Register a public destination to receive record events.
        </EmptyState>
      ) : null}
      {webhooksQuery.data && webhooksQuery.data.webhooks.length > 0 ? (
        <div className="table-wrap">
          <table>
            <caption className="sr-only">Atlas webhook endpoints</caption>
            <thead>
              <tr>
                <th scope="col">ID</th>
                <th scope="col">Name</th>
                <th scope="col">Destination</th>
                <th scope="col">Events</th>
                <th scope="col">Status</th>
                <th scope="col">Updated</th>
                <th scope="col"><span className="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody>
              {webhooksQuery.data.webhooks.map((webhook) => (
                <tr key={webhook.id}>
                  <td data-label="ID">{webhook.id}</td>
                  <td data-label="Name">{webhook.name}</td>
                  <td data-label="Destination"><span title={webhook.url}>{webhook.url}</span></td>
                  <td data-label="Events"><span className="chip-list">{webhook.event_types.map((type) => <span key={type} className="chip">{type}</span>)}</span></td>
                  <td data-label="Status"><span className={`badge ${webhook.active ? 'badge-active' : 'badge-revoked'}`}>{webhook.active ? 'active' : 'inactive'}</span></td>
                  <td data-label="Updated">{formatDate(webhook.updated_at)}</td>
                  <td data-label="Actions" className="table-actions">
                    <button type="button" className="button button-small button-secondary" onClick={() => setEditing(webhook)}>Edit</button>
                    <button type="button" className="button button-small button-secondary" onClick={() => {
                      setRotateError(null);
                      setRotating(webhook);
                    }}>Rotate secret</button>
                    <Link className="button button-small button-secondary" to={`/webhooks/${webhook.id}`}>Deliveries</Link>
                    {webhook.active ? (
                      <button type="button" className="button button-small button-danger-quiet" onClick={() => setDeactivating(webhook)}>Deactivate</button>
                    ) : null}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}

      {creating ? (
        <WebhookFormModal
          busy={createBusy}
          error={createError}
          onClose={() => {
            if (!createBusy) {
              setCreating(false);
              setCreateError(null);
            }
          }}
          onSubmit={(input) => void createWebhook(input as WebhookEndpointInput)}
        />
      ) : null}
      {editing ? (
        <WebhookFormModal
          endpoint={editing}
          busy={editMutation.isPending}
          error={editMutation.error}
          onClose={() => {
            if (!editMutation.isPending) {
              setEditing(null);
              editMutation.reset();
            }
          }}
          onSubmit={(input) => editMutation.mutate({ id: editing.id, input: input as WebhookEndpointUpdate })}
        />
      ) : null}
      {rotating ? (
        <ConfirmDialog
          title="Rotate webhook signing secret?"
          confirmLabel="Rotate secret"
          destructive
          busy={rotateBusy}
          onClose={() => {
            if (!rotateBusy) {
              setRotating(null);
              setRotateError(null);
            }
          }}
          onConfirm={() => void rotateSecret()}
        >
          <p>
            Rotate the signing secret for <strong>{rotating.name}</strong>? Consumers using the old
            secret will reject new deliveries until they are updated.
          </p>
          {rotateError ? (
            <p className="field-error" role="alert">
              {errorMessage(rotateError)}
              {errorRequestId(rotateError) ? ` Request ID: ${errorRequestId(rotateError)}` : ''}
            </p>
          ) : null}
        </ConfirmDialog>
      ) : null}
      {deactivating ? (
        <ConfirmDialog
          title="Deactivate webhook endpoint?"
          confirmLabel="Deactivate endpoint"
          destructive
          busy={deactivateMutation.isPending}
          onClose={() => {
            if (!deactivateMutation.isPending) {
              setDeactivating(null);
              deactivateMutation.reset();
            }
          }}
          onConfirm={() => deactivateMutation.mutate(deactivating.id)}
        >
          <p>
            Deactivate <strong>{deactivating.name}</strong>? Future deliveries stop and pending
            deliveries are marked failed. Delivery history is retained.
          </p>
          {deactivateMutation.error ? (
            <p className="field-error" role="alert">
              {errorMessage(deactivateMutation.error)}
              {errorRequestId(deactivateMutation.error) ? ` Request ID: ${errorRequestId(deactivateMutation.error)}` : ''}
            </p>
          ) : null}
        </ConfirmDialog>
      ) : null}
      {secretDialog ? (
        <SecretDialog
          title={secretDialog.title}
          secret={secretDialog.secret}
          description={secretDialog.description}
          onClose={() => setSecretDialog(null)}
        />
      ) : null}
    </section>
  );
}
