import { useEffect, useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import type { WebhookDelivery } from '../../api/types';
import { queryKeys } from '../../api/queryKeys';
import { useApi } from '../../auth/useAuth';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { EmptyState, ErrorState, LoadingState, Notice } from '../../components/States';
import { errorMessage, errorRequestId } from '../../lib/errors';
import { formatDate, truncate } from '../../lib/format';

export function WebhookDetailPage() {
  const api = useApi();
  const queryClient = useQueryClient();
  const params = useParams();
  const id = parseID(params.id);
  const [limit, setLimit] = useState(50);
  const [replaying, setReplaying] = useState<WebhookDelivery | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    if (notice === null) {
      return;
    }
    const timer = window.setTimeout(() => setNotice(null), 4000);
    return () => window.clearTimeout(timer);
  }, [notice]);

  const endpointQuery = useQuery({
    queryKey: queryKeys.webhook(id ?? 0),
    queryFn: () => api.getWebhook(id as number),
    enabled: id !== null,
  });
  const deliveriesQuery = useQuery({
    queryKey: queryKeys.deliveries(id ?? 0, limit),
    queryFn: () => api.listWebhookDeliveries(id as number, limit),
    enabled: id !== null,
  });
  const replayMutation = useMutation({
    mutationFn: (delivery: WebhookDelivery) => api.replayWebhookDelivery(delivery.endpoint_id, delivery.id),
    onSuccess: () => {
      setReplaying(null);
      setNotice('Delivery queued for replay.');
      void queryClient.invalidateQueries({ queryKey: ['webhook', id, 'deliveries'] });
      void queryClient.invalidateQueries({ queryKey: ['webhook', id] });
    },
  });

  if (id === null) {
    return (
      <section className="page">
        <ErrorState error={new Error('Invalid webhook endpoint ID.')} />
        <Link className="button button-secondary" to="/webhooks">Back to webhooks</Link>
      </section>
    );
  }

  return (
    <section className="page">
      <div className="page-header">
        <div>
          <p className="eyebrow"><Link to="/webhooks">Webhooks</Link> / Endpoint</p>
          <h1>{endpointQuery.data?.name ?? `Endpoint #${id}`}</h1>
          <p className="muted">Delivery history and replay controls.</p>
        </div>
        <Link className="button button-secondary" to="/webhooks">Back to endpoints</Link>
      </div>

      {notice ? <Notice tone="success" onDismiss={() => setNotice(null)}>{notice}</Notice> : null}

      {endpointQuery.isPending ? <LoadingState label="Loading webhook endpoint…" /> : null}
      {endpointQuery.isError ? <ErrorState error={endpointQuery.error} onRetry={() => void endpointQuery.refetch()} /> : null}
      {endpointQuery.data ? (
        <div className="card">
          <dl className="detail-list">
            <dt>ID</dt><dd>{endpointQuery.data.id}</dd>
            <dt>Destination</dt><dd><span className="break-all">{endpointQuery.data.url}</span></dd>
            <dt>Events</dt><dd><span className="chip-list">{endpointQuery.data.event_types.map((type) => <span key={type} className="chip">{type}</span>)}</span></dd>
            <dt>Status</dt><dd><span className={`badge ${endpointQuery.data.active ? 'badge-active' : 'badge-revoked'}`}>{endpointQuery.data.active ? 'active' : 'inactive'}</span></dd>
            <dt>Created</dt><dd>{formatDate(endpointQuery.data.created_at)}</dd>
            <dt>Updated</dt><dd>{formatDate(endpointQuery.data.updated_at)}</dd>
          </dl>
        </div>
      ) : null}

      <div className="section-heading">
        <h2>Deliveries</h2>
        <label className="field field-compact">
          <span>Rows</span>
          <select value={limit} onChange={(event) => setLimit(Number(event.target.value))}>
            {[25, 50, 100, 200].map((value) => <option key={value} value={value}>{value}</option>)}
          </select>
        </label>
      </div>

      {deliveriesQuery.isPending ? <LoadingState label="Loading deliveries…" /> : null}
      {deliveriesQuery.isError ? <ErrorState error={deliveriesQuery.error} onRetry={() => void deliveriesQuery.refetch()} /> : null}
      {deliveriesQuery.data && deliveriesQuery.data.deliveries.length === 0 ? (
        <EmptyState title="No deliveries yet">Deliveries appear after a subscribed record event is emitted.</EmptyState>
      ) : null}
      {deliveriesQuery.data && deliveriesQuery.data.deliveries.length > 0 ? (
        <div className="table-wrap">
          <table>
            <caption className="sr-only">Webhook deliveries</caption>
            <thead>
              <tr>
                <th scope="col">ID</th>
                <th scope="col">Event</th>
                <th scope="col">Status</th>
                <th scope="col">Attempts</th>
                <th scope="col">Next attempt</th>
                <th scope="col">Last error</th>
                <th scope="col">Delivered</th>
                <th scope="col"><span className="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody>
              {deliveriesQuery.data.deliveries.map((delivery) => (
                <tr key={delivery.id}>
                  <td data-label="ID">{delivery.id}</td>
                  <td data-label="Event"><code>{delivery.event_type}</code></td>
                  <td data-label="Status"><span className={`badge badge-${delivery.status}`}>{delivery.status}</span></td>
                  <td data-label="Attempts">{delivery.attempts}</td>
                  <td data-label="Next attempt">{formatDate(delivery.next_attempt_at)}</td>
                  <td data-label="Last error" title={delivery.last_error ?? undefined}>{delivery.last_error ? truncate(delivery.last_error, 60) : '—'}</td>
                  <td data-label="Delivered">{formatDate(delivery.delivered_at)}</td>
                  <td data-label="Actions" className="table-actions">
                    <button
                      type="button"
                      className="button button-small button-secondary"
                      disabled={delivery.status === 'pending' || delivery.status === 'delivering'}
                      onClick={() => {
                        replayMutation.reset();
                        setReplaying(delivery);
                      }}
                    >
                      Replay
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}

      {replaying ? (
        <ConfirmDialog
          title="Replay delivery?"
          confirmLabel="Replay delivery"
          busy={replayMutation.isPending}
          onClose={() => {
            if (!replayMutation.isPending) {
              setReplaying(null);
              replayMutation.reset();
            }
          }}
          onConfirm={() => replayMutation.mutate(replaying)}
        >
          <p>
            Reset delivery <strong>#{replaying.id}</strong> to pending? The worker will retry it with
            the original event payload. Consumers should continue deduplicating by delivery or event ID.
          </p>
          {replayMutation.error ? (
            <p className="field-error" role="alert">
              {errorMessage(replayMutation.error)}
              {errorRequestId(replayMutation.error) ? ` Request ID: ${errorRequestId(replayMutation.error)}` : ''}
            </p>
          ) : null}
        </ConfirmDialog>
      ) : null}
    </section>
  );
}

function parseID(value: string | undefined): number | null {
  if (!value) {
    return null;
  }
  const parsed = Number(value);
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : null;
}
