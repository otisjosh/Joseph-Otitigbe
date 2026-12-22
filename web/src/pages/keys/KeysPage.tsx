import { useEffect, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import type { APIKeyInput, APIKeyMetadata, KeyStatus, RoleName } from '../../api/types';
import { queryKeys } from '../../api/queryKeys';
import { useApi } from '../../auth/useAuth';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { CursorPagination } from '../../components/Pagination';
import { SecretDialog } from '../../components/SecretDialog';
import { EmptyState, ErrorState, LoadingState, Notice } from '../../components/States';
import { errorMessage, errorRequestId } from '../../lib/errors';
import { formatDate } from '../../lib/format';
import { keyStatus } from '../../lib/keys';
import { KeyExpiryModal } from './KeyExpiryModal';
import { KeyFormModal } from './KeyFormModal';
import { KeyRoleModal } from './KeyRoleModal';

interface SecretState {
  title: string;
  secret: string;
  description: string;
}

export function KeysPage() {
  const api = useApi();
  const queryClient = useQueryClient();
  const [roleFilter, setRoleFilter] = useState<'all' | RoleName>('all');
  const [statusFilter, setStatusFilter] = useState<KeyStatus>('all');
  const [limit, setLimit] = useState(50);
  const [afterID, setAfterID] = useState<number | undefined>();
  const [afterStack, setAfterStack] = useState<number[]>([]);
  const [creating, setCreating] = useState(false);
  const [createBusy, setCreateBusy] = useState(false);
  const [createError, setCreateError] = useState<unknown>(null);
  const [rotating, setRotating] = useState<APIKeyMetadata | null>(null);
  const [rotateBusy, setRotateBusy] = useState(false);
  const [rotateError, setRotateError] = useState<unknown>(null);
  const [roleKey, setRoleKey] = useState<APIKeyMetadata | null>(null);
  const [expiryKey, setExpiryKey] = useState<APIKeyMetadata | null>(null);
  const [revokeKey, setRevokeKey] = useState<APIKeyMetadata | null>(null);
  const [secretDialog, setSecretDialog] = useState<SecretState | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    if (notice === null) {
      return;
    }
    const timer = window.setTimeout(() => setNotice(null), 4000);
    return () => window.clearTimeout(timer);
  }, [notice]);

  const resetPaging = () => {
    setAfterID(undefined);
    setAfterStack([]);
  };

  const params = {
    role: roleFilter === 'all' ? undefined : roleFilter,
    status: statusFilter,
    limit,
    after_id: afterID,
  };
  const keysQuery = useQuery({
    queryKey: queryKeys.keys(params),
    queryFn: () => api.listKeys(params),
  });

  const roleMutation = useMutation({
    mutationFn: ({ id, role }: { id: number; role: RoleName }) => api.changeKeyRole(id, role),
    onSuccess: () => {
      setRoleKey(null);
      setNotice('API key role updated.');
      void queryClient.invalidateQueries({ queryKey: ['keys'] });
    },
  });
  const expiryMutation = useMutation({
    mutationFn: ({ id, expiresAt }: { id: number; expiresAt: string | null }) => api.updateKeyExpiry(id, expiresAt),
    onSuccess: () => {
      setExpiryKey(null);
      setNotice('API key expiry updated.');
      void queryClient.invalidateQueries({ queryKey: ['keys'] });
    },
  });
  const revokeMutation = useMutation({
    mutationFn: (id: number) => api.revokeKey(id),
    onSuccess: () => {
      setRevokeKey(null);
      setNotice('API key revoked.');
      void queryClient.invalidateQueries({ queryKey: ['keys'] });
    },
  });

  const createKey = async (input: APIKeyInput) => {
    setCreateBusy(true);
    setCreateError(null);
    try {
      const provisioned = await api.createKey(input);
      setCreating(false);
      setSecretDialog({
        title: 'API key created',
        secret: provisioned.api_key,
        description: `Store the secret for ${provisioned.name} now. It is shown only once and is not retained by Atlas Admin.`,
      });
      setNotice('API key created.');
      void queryClient.invalidateQueries({ queryKey: ['keys'] });
    } catch (error) {
      setCreateError(error);
    } finally {
      setCreateBusy(false);
    }
  };

  const rotateKey = async () => {
    if (rotating === null) {
      return;
    }
    setRotateBusy(true);
    setRotateError(null);
    try {
      const provisioned = await api.rotateKey(rotating.id);
      setRotating(null);
      setSecretDialog({
        title: 'API key rotated',
        secret: provisioned.api_key,
        description: `The previous key for ${provisioned.name} is no longer valid. Store the replacement secret now; it is shown only once.`,
      });
      setNotice('API key rotated.');
      void queryClient.invalidateQueries({ queryKey: ['keys'] });
    } catch (error) {
      setRotateError(error);
    } finally {
      setRotateBusy(false);
    }
  };

  const nextPage = () => {
    if (!keysQuery.data || keysQuery.data.length === 0) {
      return;
    }
    setAfterStack((stack) => [...stack, afterID ?? 0]);
    setAfterID(keysQuery.data[keysQuery.data.length - 1].id);
  };
  const previousPage = () => {
    const stack = [...afterStack];
    const previous = stack.pop() ?? 0;
    setAfterStack(stack);
    setAfterID(previous === 0 ? undefined : previous);
  };

  return (
    <section className="page">
      <div className="page-header">
        <div>
          <p className="eyebrow">Access</p>
          <h1>API keys</h1>
          <p className="muted">Inventory and lifecycle controls for Atlas API credentials.</p>
        </div>
        <button
          type="button"
          className="button button-primary"
          onClick={() => {
            setCreateError(null);
            setCreating(true);
          }}
        >
          Create API key
        </button>
      </div>

      {notice ? <Notice tone="success" onDismiss={() => setNotice(null)}>{notice}</Notice> : null}

      <div className="toolbar">
        <label className="field field-compact">
          <span>Role</span>
          <select value={roleFilter} onChange={(event) => {
              setRoleFilter(event.target.value as 'all' | RoleName);
              resetPaging();
            }}>
            <option value="all">All roles</option>
            <option value="reader">Reader</option>
            <option value="writer">Writer</option>
            <option value="admin">Admin</option>
          </select>
        </label>
        <label className="field field-compact">
          <span>Status</span>
          <select value={statusFilter} onChange={(event) => {
              setStatusFilter(event.target.value as KeyStatus);
              resetPaging();
            }}>
            <option value="all">All statuses</option>
            <option value="active">Active</option>
            <option value="revoked">Revoked</option>
            <option value="expired">Expired</option>
          </select>
        </label>
        <label className="field field-compact">
          <span>Rows</span>
          <select value={limit} onChange={(event) => {
              setLimit(Number(event.target.value));
              resetPaging();
            }}>
            {[25, 50, 100, 200].map((value) => <option key={value} value={value}>{value}</option>)}
          </select>
        </label>
      </div>

      {keysQuery.isPending ? <LoadingState label="Loading API keys…" /> : null}
      {keysQuery.isError && !keysQuery.data ? <ErrorState error={keysQuery.error} onRetry={() => void keysQuery.refetch()} /> : null}
      {keysQuery.data && keysQuery.data.length === 0 ? (
        <EmptyState
          title="No API keys match"
          action={
            <button type="button" className="button button-primary" onClick={() => setCreating(true)}>
              Create an API key
            </button>
          }
        >
          Adjust the filters or provision a new credential.
        </EmptyState>
      ) : null}
      {keysQuery.data && keysQuery.data.length > 0 ? (
        <>
          <div className="table-wrap">
            <table>
              <caption className="sr-only">Atlas API keys</caption>
              <thead>
                <tr>
                  <th scope="col">ID</th>
                  <th scope="col">Name</th>
                  <th scope="col">Role</th>
                  <th scope="col">Status</th>
                  <th scope="col">Created</th>
                  <th scope="col">Last used</th>
                  <th scope="col">Expires</th>
                  <th scope="col"><span className="sr-only">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                {keysQuery.data.map((key) => {
                  const status = keyStatus(key);
                  return (
                    <tr key={key.id}>
                      <td data-label="ID">{key.id}</td>
                      <td data-label="Name">
                        <span title={key.public_id}>{key.name}</span>
                      </td>
                      <td data-label="Role"><span className="badge">{key.role}</span></td>
                      <td data-label="Status"><span className={`badge badge-${status}`}>{status}</span></td>
                      <td data-label="Created">{formatDate(key.created_at)}</td>
                      <td data-label="Last used">{formatDate(key.last_used_at)}</td>
                      <td data-label="Expires">{key.expires_at ? formatDate(key.expires_at) : 'Never'}</td>
                      <td data-label="Actions" className="table-actions">
                        {status !== 'revoked' ? (
                          <>
                            <button type="button" className="button button-small button-secondary" onClick={() => {
                              setRotateError(null);
                              setRotating(key);
                            }}>
                              Rotate
                            </button>
                            {status === 'active' ? (
                              <>
                                <button type="button" className="button button-small button-secondary" onClick={() => setRoleKey(key)}>
                                  Role
                                </button>
                                <button type="button" className="button button-small button-secondary" onClick={() => setExpiryKey(key)}>
                                  Expiry
                                </button>
                                <button type="button" className="button button-small button-danger-quiet" onClick={() => setRevokeKey(key)}>
                                  Revoke
                                </button>
                              </>
                            ) : null}
                          </>
                        ) : <span className="muted">Revoked</span>}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          <CursorPagination
            hasNext={keysQuery.data.length === limit}
            hasPrevious={afterStack.length > 0}
            onNext={nextPage}
            onPrevious={previousPage}
            busy={keysQuery.isFetching}
          />
        </>
      ) : null}

      {creating ? (
        <KeyFormModal
          busy={createBusy}
          error={createError}
          onClose={() => {
            if (!createBusy) {
              setCreating(false);
              setCreateError(null);
            }
          }}
          onSubmit={(input) => void createKey(input)}
        />
      ) : null}
      {rotating ? (
        <ConfirmDialog
          title="Rotate API key?"
          confirmLabel="Rotate key"
          destructive
          busy={rotateBusy}
          onClose={() => {
            if (!rotateBusy) {
              setRotating(null);
              setRotateError(null);
            }
          }}
          onConfirm={() => void rotateKey()}
        >
          <p>
            Rotate <strong>{rotating.name}</strong>? The existing secret will stop working immediately.
            The replacement secret is shown once.
          </p>
          {rotateError ? (
            <p className="field-error" role="alert">
              {errorMessage(rotateError)}
              {errorRequestId(rotateError) ? ` Request ID: ${errorRequestId(rotateError)}` : ''}
            </p>
          ) : null}
        </ConfirmDialog>
      ) : null}
      {roleKey ? (
        <KeyRoleModal
          keyMetadata={roleKey}
          busy={roleMutation.isPending}
          error={roleMutation.error}
          onClose={() => {
            if (!roleMutation.isPending) {
              setRoleKey(null);
              roleMutation.reset();
            }
          }}
          onSubmit={(role) => roleMutation.mutate({ id: roleKey.id, role })}
        />
      ) : null}
      {expiryKey ? (
        <KeyExpiryModal
          keyMetadata={expiryKey}
          busy={expiryMutation.isPending}
          error={expiryMutation.error}
          onClose={() => {
            if (!expiryMutation.isPending) {
              setExpiryKey(null);
              expiryMutation.reset();
            }
          }}
          onSubmit={(expiresAt) => expiryMutation.mutate({ id: expiryKey.id, expiresAt })}
        />
      ) : null}
      {revokeKey ? (
        <ConfirmDialog
          title="Revoke API key?"
          confirmLabel="Revoke key"
          destructive
          busy={revokeMutation.isPending}
          onClose={() => {
            if (!revokeMutation.isPending) {
              setRevokeKey(null);
              revokeMutation.reset();
            }
          }}
          onConfirm={() => revokeMutation.mutate(revokeKey.id)}
        >
          <p>
            Revoke <strong>{revokeKey.name}</strong>? Requests using this key will fail immediately.
            Atlas refuses to revoke the last active administrator.
          </p>
          {revokeMutation.error ? (
            <p className="field-error" role="alert">
              {errorMessage(revokeMutation.error)}
              {errorRequestId(revokeMutation.error) ? ` Request ID: ${errorRequestId(revokeMutation.error)}` : ''}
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
