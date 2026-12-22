import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ApiClient } from '../../api/client';
import type { Record } from '../../api/types';
import { renderWithProviders } from '../../test/render';
import { RecordsPage } from './RecordsPage';

const record: Record = {
  id: 1,
  name: 'Ada Lovelace',
  email: 'ada@example.com',
  created_at: '2026-01-01T12:00:00Z',
  updated_at: '2026-01-01T12:00:00Z',
};

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

describe('RecordsPage destructive actions', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('requires confirmation before deleting a record', async () => {
    let records = [record];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      if (url.startsWith('/records') && method === 'GET') {
        return jsonResponse({ records, next_cursor: null });
      }
      if (url === '/records/1' && method === 'DELETE') {
        records = [];
        return new Response(null, { status: 204 });
      }
      return jsonResponse({ error: { code: 'not_found', message: 'unexpected request' } }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();
    renderWithProviders(<RecordsPage />, new ApiClient('atlas_test_key'));

    await user.click(await screen.findByRole('button', { name: 'Delete' }));
    expect(screen.getByRole('dialog')).toHaveTextContent('Delete record?');
    expect(fetchMock.mock.calls.some(([, init]) => init?.method === 'DELETE')).toBe(false);

    await user.click(screen.getByRole('button', { name: 'Delete record' }));

    expect(await screen.findByText('No records yet')).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith('/records/1', expect.objectContaining({ method: 'DELETE' }));
  });

  it('validates a new record before submitting it', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      if (url.startsWith('/records') && method === 'GET') {
        return jsonResponse({ records: [], next_cursor: null });
      }
      return jsonResponse({ error: { code: 'not_found', message: 'unexpected request' } }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();
    renderWithProviders(<RecordsPage />, new ApiClient('atlas_test_key'));

    await user.click(await screen.findByRole('button', { name: 'Create record' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Name and email are required');
    expect(fetchMock.mock.calls.some(([, init]) => init?.method === 'POST')).toBe(false);
  });
});
