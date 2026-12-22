import { useEffect, useState } from 'react';
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import type { Record, RecordInput } from '../../api/types';
import { queryKeys } from '../../api/queryKeys';
import { useApi } from '../../auth/useAuth';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { CursorPagination } from '../../components/Pagination';
import { EmptyState, ErrorState, LoadingState, Notice } from '../../components/States';
import { errorMessage, errorRequestId } from '../../lib/errors';
import { formatDate, truncate } from '../../lib/format';
import { useDebouncedValue } from '../../lib/useDebouncedValue';
import { RecordFormModal } from './RecordFormModal';

export function RecordsPage() {
  const api = useApi();
  const queryClient = useQueryClient();
  const [search, setSearch] = useState('');
  const debouncedSearch = useDebouncedValue(search);
  const [order, setOrder] = useState<'asc' | 'desc'>('desc');
  const [limit, setLimit] = useState(25);
  const [cursor, setCursor] = useState<string | undefined>();
  const [cursorStack, setCursorStack] = useState<string[]>([]);
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<Record | null>(null);
  const [deleting, setDeleting] = useState<Record | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    if (notice === null) {
      return;
    }
    const timer = window.setTimeout(() => setNotice(null), 4000);
    return () => window.clearTimeout(timer);
  }, [notice]);

  const resetPaging = () => {
    setCursor(undefined);
    setCursorStack([]);
  };

  const params = {
    q: debouncedSearch.trim() || undefined,
    order,
    limit,
    cursor,
  };
  const recordsQuery = useQuery({
    queryKey: queryKeys.records(params),
    queryFn: ({ signal }) => api.listRecords(params, signal),
    placeholderData: keepPreviousData,
  });

  const createMutation = useMutation({
    mutationFn: ({ input, key }: { input: RecordInput; key: string }) => api.createRecord(input, key),
    onSuccess: () => {
      setCreating(false);
      setNotice('Record created.');
      void queryClient.invalidateQueries({ queryKey: ['records'] });
    },
  });
  const editMutation = useMutation({
    mutationFn: ({ id, input }: { id: number; input: RecordInput }) => api.updateRecord(id, input),
    onSuccess: () => {
      setEditing(null);
      setNotice('Record updated.');
      void queryClient.invalidateQueries({ queryKey: ['records'] });
    },
  });
  const deleteMutation = useMutation({
    mutationFn: (id: number) => api.deleteRecord(id),
    onSuccess: () => {
      setDeleting(null);
      setNotice('Record deleted.');
      void queryClient.invalidateQueries({ queryKey: ['records'] });
    },
  });

  const nextPage = () => {
    if (!recordsQuery.data?.next_cursor) {
      return;
    }
    setCursorStack((stack) => [...stack, cursor ?? '']);
    setCursor(recordsQuery.data.next_cursor);
  };
  const previousPage = () => {
    const stack = [...cursorStack];
    const previous = stack.pop() ?? '';
    setCursorStack(stack);
    setCursor(previous === '' ? undefined : previous);
  };

  return (
    <section className="page">
      <div className="page-header">
        <div>
          <p className="eyebrow">Directory</p>
          <h1>Records</h1>
          <p className="muted">Search, inspect, and manage Atlas records.</p>
        </div>
        <button type="button" className="button button-primary" onClick={() => setCreating(true)}>
          Create record
        </button>
      </div>

      {notice ? <Notice tone="success" onDismiss={() => setNotice(null)}>{notice}</Notice> : null}

      <div className="toolbar">
        <label className="field field-search">
          <span>Search records</span>
          <input
            type="search"
            value={search}
            onChange={(event) => {
              setSearch(event.target.value);
              resetPaging();
            }}
            placeholder="Search by name or email"
          />
        </label>
        <label className="field field-compact">
          <span>Order</span>
          <select value={order} onChange={(event) => {
              setOrder(event.target.value as 'asc' | 'desc');
              resetPaging();
            }}>
            <option value="desc">Newest first</option>
            <option value="asc">Oldest first</option>
          </select>
        </label>
        <label className="field field-compact">
          <span>Rows</span>
          <select value={limit} onChange={(event) => {
              setLimit(Number(event.target.value));
              resetPaging();
            }}>
            {[10, 25, 50, 100].map((value) => <option key={value} value={value}>{value}</option>)}
          </select>
        </label>
      </div>

      {recordsQuery.isPending ? <LoadingState label="Loading records…" /> : null}
      {recordsQuery.isError && !recordsQuery.data ? (
        <ErrorState error={recordsQuery.error} onRetry={() => void recordsQuery.refetch()} />
      ) : null}
      {recordsQuery.data && recordsQuery.data.records.length === 0 ? (
        <EmptyState
          title={debouncedSearch ? 'No matching records' : 'No records yet'}
          action={
            <button type="button" className="button button-primary" onClick={() => setCreating(true)}>
              Create the first record
            </button>
          }
        >
          {debouncedSearch ? 'Try a different search term.' : 'Records created through the API will appear here.'}
        </EmptyState>
      ) : null}
      {recordsQuery.data && recordsQuery.data.records.length > 0 ? (
        <>
          <div className="table-wrap">
            <table>
              <caption className="sr-only">Atlas records</caption>
              <thead>
                <tr>
                  <th scope="col">ID</th>
                  <th scope="col">Name</th>
                  <th scope="col">Email</th>
                  <th scope="col">Created</th>
                  <th scope="col">Updated</th>
                  <th scope="col"><span className="sr-only">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                {recordsQuery.data.records.map((record) => (
                  <tr key={record.id}>
                    <td data-label="ID">{record.id}</td>
                    <td data-label="Name">{record.name}</td>
                    <td data-label="Email" title={record.email}>{truncate(record.email, 42)}</td>
                    <td data-label="Created">{formatDate(record.created_at)}</td>
                    <td data-label="Updated">{formatDate(record.updated_at)}</td>
                    <td data-label="Actions" className="table-actions">
                      <button type="button" className="button button-small button-secondary" onClick={() => setEditing(record)}>
                        Edit
                      </button>
                      <button type="button" className="button button-small button-danger-quiet" onClick={() => setDeleting(record)}>
                        Delete
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <CursorPagination
            hasNext={Boolean(recordsQuery.data.next_cursor)}
            hasPrevious={cursorStack.length > 0}
            onNext={nextPage}
            onPrevious={previousPage}
            busy={recordsQuery.isFetching}
          />
        </>
      ) : null}

      {creating ? (
        <RecordFormModal
          busy={createMutation.isPending}
          error={createMutation.error}
          onClose={() => {
            if (!createMutation.isPending) {
              setCreating(false);
              createMutation.reset();
            }
          }}
          onSubmit={(input, key) => createMutation.mutate({ input, key })}
        />
      ) : null}
      {editing ? (
        <RecordFormModal
          record={editing}
          busy={editMutation.isPending}
          error={editMutation.error}
          onClose={() => {
            if (!editMutation.isPending) {
              setEditing(null);
              editMutation.reset();
            }
          }}
          onSubmit={(input) => editMutation.mutate({ id: editing.id, input })}
        />
      ) : null}
      {deleting ? (
        <ConfirmDialog
          title="Delete record?"
          confirmLabel="Delete record"
          destructive
          busy={deleteMutation.isPending}
          onClose={() => {
            if (!deleteMutation.isPending) {
              setDeleting(null);
              deleteMutation.reset();
            }
          }}
          onConfirm={() => deleteMutation.mutate(deleting.id)}
        >
          <p>
            Delete <strong>{deleting.name}</strong> ({deleting.email})? This action cannot be undone.
          </p>
          {deleteMutation.error ? (
            <p className="field-error" role="alert">
              {errorMessage(deleteMutation.error)}
              {errorRequestId(deleteMutation.error) ? ` Request ID: ${errorRequestId(deleteMutation.error)}` : ''}
            </p>
          ) : null}
        </ConfirmDialog>
      ) : null}
    </section>
  );
}
