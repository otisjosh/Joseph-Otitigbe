import { ApiError } from '../api/client';

export function errorMessage(error: unknown, fallback = 'The request could not be completed.'): string {
  return error instanceof Error && error.message !== '' ? error.message : fallback;
}

export function errorRequestId(error: unknown): string | undefined {
  return error instanceof ApiError ? error.requestId : undefined;
}
