import type { components } from './schema';

export type Record = components['schemas']['Record'];
export type RecordInput = components['schemas']['RecordInput'];
export type RecordUpdateInput = components['schemas']['RecordUpdateInput'];
export type RecordPage = components['schemas']['RecordPage'];
export type APIKeyMetadata = components['schemas']['APIKeyMetadata'];
export type APIKeyProvisioned = components['schemas']['APIKeyProvisioned'];
export type APIKeyInput = components['schemas']['APIKeyInput'];
export type APIKeyRotationInput = components['schemas']['APIKeyRotationInput'];
export type Role = components['schemas']['Role'];
export type RoleName = components['schemas']['RoleName'];
export type AuditEvent = components['schemas']['AuditEvent'];
export type AuditEventPage = components['schemas']['AuditEventPage'];
export type WebhookEndpoint = components['schemas']['WebhookEndpoint'];
export type WebhookEndpointProvisioned = components['schemas']['WebhookEndpointProvisioned'];
export type WebhookEndpointInput = components['schemas']['WebhookEndpointInput'];
export type WebhookEndpointUpdate = components['schemas']['WebhookEndpointUpdate'];
export type WebhookEventType = components['schemas']['WebhookEventType'];
export type WebhookDelivery = components['schemas']['WebhookDelivery'];
export type WebhookDeliveryList = components['schemas']['WebhookDeliveryList'];

export type KeyStatus = 'all' | 'active' | 'revoked' | 'expired';

export interface RecordListParams {
  q?: string;
  name?: string;
  email?: string;
  created_after?: string;
  created_before?: string;
  limit?: number;
  cursor?: string;
  order?: 'asc' | 'desc';
}

export interface KeyListParams {
  role?: RoleName;
  status?: KeyStatus;
  after_id?: number;
  limit?: number;
}

export interface AuditListParams {
  limit?: number;
  before_id?: number;
  action?: string;
  resource_type?: AuditEvent['resource_type'];
  actor_key_id?: number;
  outcome?: 'success' | 'failure';
  since?: string;
  until?: string;
}

export const webhookEventTypes: WebhookEventType[] = ['record.created', 'record.updated', 'record.deleted'];
