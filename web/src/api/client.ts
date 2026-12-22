import type {
  APIKeyInput,
  APIKeyMetadata,
  APIKeyProvisioned,
  APIKeyRotationInput,
  AuditEventPage,
  AuditListParams,
  KeyListParams,
  Record,
  RecordInput,
  RecordListParams,
  RecordPage,
  RecordUpdateInput,
  Role,
  RoleName,
  WebhookDelivery,
  WebhookDeliveryList,
  WebhookEndpoint,
  WebhookEndpointInput,
  WebhookEndpointProvisioned,
  WebhookEndpointUpdate,
} from './types';

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly requestId?: string;

  constructor(status: number, code: string, message: string, requestId?: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.requestId = requestId;
  }
}

interface RequestOptions {
  method?: string;
  body?: unknown;
  headers?: { [key: string]: string };
  signal?: AbortSignal;
}

export class ApiClient {
  private readonly token: string;
  private readonly onUnauthorized?: () => void;

  constructor(token: string, onUnauthorized?: () => void) {
    this.token = token;
    this.onUnauthorized = onUnauthorized;
  }

  listRecords(params: RecordListParams = {}, signal?: AbortSignal): Promise<RecordPage> {
    return this.request(`/records${query(params)}`, { signal });
  }

  createRecord(input: RecordInput, idempotencyKey: string): Promise<Record> {
    return this.request('/records', {
      method: 'POST',
      body: input,
      headers: { 'Idempotency-Key': idempotencyKey },
    });
  }

  getRecord(id: number): Promise<Record> {
    return this.request(`/records/${id}`);
  }

  updateRecord(id: number, input: RecordUpdateInput): Promise<Record> {
    return this.request(`/records/${id}`, { method: 'PATCH', body: input });
  }

  deleteRecord(id: number): Promise<void> {
    return this.request(`/records/${id}`, { method: 'DELETE' });
  }

  listKeys(params: KeyListParams = {}): Promise<APIKeyMetadata[]> {
    return this.request(`/api-keys${query(params)}`);
  }

  createKey(input: APIKeyInput): Promise<APIKeyProvisioned> {
    return this.request('/api-keys', { method: 'POST', body: input });
  }

  changeKeyRole(id: number, role: RoleName): Promise<APIKeyMetadata> {
    return this.request(`/api-keys/${id}/role`, { method: 'PATCH', body: { role } });
  }

  updateKeyExpiry(id: number, expiresAt: string | null): Promise<APIKeyMetadata> {
    return this.request(`/api-keys/${id}/expiry`, { method: 'PATCH', body: { expires_at: expiresAt } });
  }

  rotateKey(id: number, input: APIKeyRotationInput = {}): Promise<APIKeyProvisioned> {
    return this.request(`/api-keys/${id}/rotate`, { method: 'POST', body: input });
  }

  revokeKey(id: number): Promise<APIKeyMetadata> {
    return this.request(`/api-keys/${id}`, { method: 'DELETE' });
  }

  listRoles(): Promise<Role[]> {
    return this.request('/roles');
  }

  listAuditEvents(params: AuditListParams = {}): Promise<AuditEventPage> {
    return this.request(`/audit-logs${query(params)}`);
  }

  listWebhooks(): Promise<{ webhooks: WebhookEndpoint[] }> {
    return this.request('/webhooks');
  }

  getWebhook(id: number): Promise<WebhookEndpoint> {
    return this.request(`/webhooks/${id}`);
  }

  createWebhook(input: WebhookEndpointInput): Promise<WebhookEndpointProvisioned> {
    return this.request('/webhooks', { method: 'POST', body: input });
  }

  updateWebhook(id: number, input: WebhookEndpointUpdate): Promise<WebhookEndpoint> {
    return this.request(`/webhooks/${id}`, { method: 'PATCH', body: input });
  }

  deactivateWebhook(id: number): Promise<WebhookEndpoint> {
    return this.request(`/webhooks/${id}`, { method: 'DELETE' });
  }

  rotateWebhookSecret(id: number): Promise<WebhookEndpointProvisioned> {
    return this.request(`/webhooks/${id}/rotate-secret`, { method: 'POST', body: {} });
  }

  listWebhookDeliveries(id: number, limit = 50): Promise<WebhookDeliveryList> {
    return this.request(`/webhooks/${id}/deliveries${query({ limit })}`);
  }

  replayWebhookDelivery(id: number, deliveryID: number): Promise<WebhookDelivery> {
    return this.request(`/webhooks/${id}/deliveries/${deliveryID}/replay`, { method: 'POST' });
  }

  private async request<T>(path: string, options: RequestOptions = {}): Promise<T> {
    const headers: { [key: string]: string } = {
      Accept: 'application/json',
      ...options.headers,
    };
    if (options.body !== undefined) {
      headers['Content-Type'] = 'application/json';
    }

    const response = await fetch(path, {
      method: options.method ?? 'GET',
      headers: { ...headers, Authorization: `Bearer ${this.token}` },
      body: options.body === undefined ? undefined : JSON.stringify(options.body),
      signal: options.signal,
      cache: 'no-store',
      credentials: 'same-origin',
      referrerPolicy: 'no-referrer',
    });

    const text = await response.text();
    let payload: unknown;
    if (text !== '') {
      try {
        payload = JSON.parse(text);
      } catch {
        payload = undefined;
      }
    }

    if (!response.ok) {
      const error = readError(payload, response.status);
      if (response.status === 401) {
        this.onUnauthorized?.();
      }
      throw new ApiError(response.status, error.code, error.message, response.headers.get('X-Request-ID') ?? undefined);
    }

    return payload as T;
  }
}

function query(values: object): string {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(values)) {
    if (value !== undefined && value !== null && value !== '') {
      params.set(key, String(value));
    }
  }
  const encoded = params.toString();
  return encoded === '' ? '' : `?${encoded}`;
}

function readError(payload: unknown, status: number): { code: string; message: string } {
  if (typeof payload === 'object' && payload !== null && 'error' in payload) {
    const error = (payload as { error?: { code?: unknown; message?: unknown } }).error;
    if (typeof error?.code === 'string' && typeof error?.message === 'string') {
      return { code: error.code, message: error.message };
    }
  }
  return { code: 'http_error', message: `Request failed with status ${status}` };
}
