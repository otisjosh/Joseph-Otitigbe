import type { AuditListParams, KeyListParams, RecordListParams } from './types';

export const queryKeys = {
  records: (params: RecordListParams) => ['records', params] as const,
  record: (id: number) => ['record', id] as const,
  keys: (params: KeyListParams) => ['keys', params] as const,
  roles: () => ['roles'] as const,
  audit: (params: AuditListParams) => ['audit', params] as const,
  webhooks: () => ['webhooks'] as const,
  webhook: (id: number) => ['webhook', id] as const,
  deliveries: (id: number, limit: number) => ['webhook', id, 'deliveries', limit] as const,
};
