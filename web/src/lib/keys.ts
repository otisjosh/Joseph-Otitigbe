import type { APIKeyMetadata } from '../api/types';

export type KeyLifecycleStatus = 'active' | 'revoked' | 'expired';

export function keyStatus(key: APIKeyMetadata, now = Date.now()): KeyLifecycleStatus {
  if (key.revoked_at) {
    return 'revoked';
  }
  if (key.expires_at && new Date(key.expires_at).getTime() <= now) {
    return 'expired';
  }
  return 'active';
}
