import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import type { AuditEvent, AuditListParams } from '../../api/types';
import { queryKeys } from '../../api/queryKeys';
import { useApi } from '../../auth/useAuth';
import { CursorPagination } from '../../components/Pagination';
import { Modal } from '../../components/Modal';
import { EmptyState, ErrorState, LoadingState } from '../../components/States';
import { formatDate, fromDateTimeLocal } from '../../lib/format';
import { useDebouncedValue } from '../../lib/useDebouncedValue';

const resourceTypes: AuditEvent['resource_type'][] = ['record', 'api_key', 'authentication', 'webhook_endpoint'];

export function AuditPage() {
  const api = useApi();
  const [action, setAction] = useState('');
  const [resourceType, setResourceType] = useState<'all' | AuditEvent['resource_type']>('all');
  const [actorKeyID, setActorKeyID] = useState('');
  const [outcome, setOutcome] = useState<'all' | 'success' | 'failure'>('all');
  const [since, setSince] = useState('');
  const [until, setUntil] = useState('');
  const [limit, setLimit] = useState(50);
  const [beforeID, setBeforeID] = useState<number | undefined>();
  const [pageStack, setPageStack] = useState<number[]>([]);
  const [selected, setSelected] = useState<AuditEvent | null>(null);

  const debouncedAction = useDebouncedValue(action);
  const debouncedActor = useDebouncedValue(actorKeyID);

  const resetPaging = () => {
    setBeforeID(undefined);
    setPageStack([]);
  };

  const params: AuditListParams = {
    limit,
    before_id: beforeID,
    action: debouncedAction.trim() || undefined,
    resource_type: resourceType === 'all' ? undefined : resourceType,
    actor_key_id: parsePositiveInteger(debouncedActor),
    outcome: outcome === 'all' ? undefined : outcome,
    since: fromDateTimeLocal(since) ?? undefined,
    until: fromDateTimeLocal(until) ?? undefined,
  };
  const auditQuery = useQuery({
    queryKey: queryKeys.audit(params),
    queryFn: () => api.listAuditEvents(params),
  });

  const events = auditQuery.data?.events ?? [];
  const nextPage = () => {
    if (events.length === 0) {
      return;
    }
    setPageStack((stack) => [...stack, beforeID ?? 0]);
    setBeforeID(events[events.length - 1].id);
  };
  const previousPage = () => {
    const stack = [...pageStack];
    const previous = stack.pop() ?? 0;
    setPageStack(stack);
    setBeforeID(previous === 0 ? undefined : previous);
  };
  const clearFilters = () => {
    setAction('');
    setResourceType('all');
    setActorKeyID('');
    setOutcome('all');
    setSince('');
    setUntil('');
    setLimit(50);
    resetPaging();
  };

  return (
    <section className="page">
      <div className="page-header">
        <div>
          <p className="eyebrow">Governance</p>
          <h1>Audit log</h1>
          <p className="muted">Newest events first. Use filters to narrow the trail.</p>
        </div>
      </div>

      <div className="toolbar toolbar-audit">
        <label className="field">
          <span>Action</span>
          <input value={action} onChange={(event) => {
              setAction(event.target.value);
              resetPaging();
            }} placeholder="record.created" />
        </label>
        <label className="field field-compact">
          <span>Resource</span>
          <select value={resourceType} onChange={(event) => {
              setResourceType(event.target.value as 'all' | AuditEvent['resource_type']);
              resetPaging();
            }}>
            <option value="all">All resources</option>
            {resourceTypes.map((value) => <option key={value} value={value}>{value}</option>)}
          </select>
        </label>
        <label className="field field-compact">
          <span>Actor key ID</span>
          <input inputMode="numeric" value={actorKeyID} onChange={(event) => {
              setActorKeyID(event.target.value);
              resetPaging();
            }} placeholder="Any" />
        </label>
        <label className="field field-compact">
          <span>Outcome</span>
          <select value={outcome} onChange={(event) => {
              setOutcome(event.target.value as 'all' | 'success' | 'failure');
              resetPaging();
            }}>
            <option value="all">All outcomes</option>
            <option value="success">Success</option>
            <option value="failure">Failure</option>
          </select>
        </label>
        <label className="field field-compact">
          <span>Since</span>
          <input type="datetime-local" value={since} onChange={(event) => {
              setSince(event.target.value);
              resetPaging();
            }} />
        </label>
        <label className="field field-compact">
          <span>Until</span>
          <input type="datetime-local" value={until} onChange={(event) => {
              setUntil(event.target.value);
              resetPaging();
            }} />
        </label>
        <label className="field field-compact">
          <span>Rows</span>
          <select value={limit} onChange={(event) => {
              setLimit(Number(event.target.value));
              resetPaging();
            }}>
            {[25, 50, 100, 200, 500].map((value) => <option key={value} value={value}>{value}</option>)}
          </select>
        </label>
        <button type="button" className="button button-secondary" onClick={clearFilters}>Clear filters</button>
      </div>

      {auditQuery.isPending ? <LoadingState label="Loading audit events…" /> : null}
      {auditQuery.isError && !auditQuery.data ? <ErrorState error={auditQuery.error} onRetry={() => void auditQuery.refetch()} /> : null}
      {auditQuery.data && events.length === 0 ? <EmptyState title="No audit events match">Adjust the filters and try again.</EmptyState> : null}
      {events.length > 0 ? (
        <>
          <div className="table-wrap">
            <table>
              <caption className="sr-only">Atlas audit events</caption>
              <thead>
                <tr>
                  <th scope="col">ID</th>
                  <th scope="col">Time</th>
                  <th scope="col">Action</th>
                  <th scope="col">Resource</th>
                  <th scope="col">Actor</th>
                  <th scope="col">Outcome</th>
                  <th scope="col"><span className="sr-only">Details</span></th>
                </tr>
              </thead>
              <tbody>
                {events.map((event) => (
                  <tr key={event.id}>
                    <td data-label="ID">{event.id}</td>
                    <td data-label="Time">{formatDate(event.occurred_at)}</td>
                    <td data-label="Action"><code>{event.action}</code></td>
                    <td data-label="Resource">{event.resource_type}{event.resource_id ? ` #${event.resource_id}` : ''}</td>
                    <td data-label="Actor">{event.actor_key_id ?? '—'}</td>
                    <td data-label="Outcome">{event.outcome ? <span className={`badge badge-${event.outcome}`}>{event.outcome}</span> : '—'}</td>
                    <td data-label="Details" className="table-actions">
                      <button type="button" className="button button-small button-secondary" onClick={() => setSelected(event)}>
                        View
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <CursorPagination
            hasNext={events.length === limit}
            hasPrevious={pageStack.length > 0}
            onNext={nextPage}
            onPrevious={previousPage}
            busy={auditQuery.isFetching}
          />
        </>
      ) : null}

      {selected ? (
        <Modal title={`Audit event #${selected.id}`} description={selected.action} onClose={() => setSelected(null)}>
          <dl className="detail-list">
            <dt>Occurred</dt><dd>{formatDate(selected.occurred_at)}</dd>
            <dt>Resource</dt><dd>{selected.resource_type}{selected.resource_id ? ` #${selected.resource_id}` : ''}</dd>
            <dt>Actor key</dt><dd>{selected.actor_key_id ?? '—'}</dd>
            <dt>Outcome</dt><dd>{selected.outcome ?? '—'}</dd>
            <dt>Request ID</dt><dd><code>{selected.request_id ?? '—'}</code></dd>
          </dl>
          <h3>Details</h3>
          <pre className="json-block">{JSON.stringify(selected.details, null, 2)}</pre>
        </Modal>
      ) : null}
    </section>
  );
}

function parsePositiveInteger(value: string): number | undefined {
  const parsed = Number(value);
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : undefined;
}
