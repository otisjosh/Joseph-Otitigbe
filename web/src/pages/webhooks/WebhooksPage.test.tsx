import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ApiClient } from '../../api/client';
import type { WebhookEndpoint } from '../../api/types';
import { renderWithProviders } from '../../test/render';
import { WebhooksPage } from './WebhooksPage';

const endpoint: WebhookEndpoint = {
  id: 1,
  name: 'Billing sync',
  url: 'https://example.com/hooks/atlas',
  event_types: ['record.created'],
  active: true,
  created_at: '2026-01-01T12:00:00Z',
  updated_at: '2026-01-01T12:00:00Z',
  created_by_key_id: 1,
};

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

describe('WebhooksPage', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('shows a new webhook secret once without caching it', async () => {
    const secret = 'whsec_created_secret_value_1234567890';
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      if (url === '/webhooks' && method === 'GET') {
        return jsonResponse({ webhooks: [] });
      }
      if (url === '/webhooks' && method === 'POST') {
        return jsonResponse({ ...endpoint, secret }, 201);
      }
      return jsonResponse({ error: { code: 'not_found', message: 'unexpected request' } }, 404);
    }));
    const user = userEvent.setup();
    const { queryClient } = renderWithProviders(<WebhooksPage />, new ApiClient('atlas_test_key'));

    await user.click(await screen.findByRole('button', { name: 'Create endpoint' }));
    const dialog = await screen.findByRole('dialog');
    await user.type(within(dialog).getByLabelText('Name'), 'Billing sync');
    await user.type(within(dialog).getByLabelText('Destination URL'), 'https://example.com/hooks/atlas');
    await user.click(within(dialog).getByRole('button', { name: 'Create endpoint' }));

    expect(await screen.findByTestId('secret-value')).toHaveTextContent(secret);
    expect(JSON.stringify(queryClient.getQueryCache().getAll().map((query) => query.state.data))).not.toContain(secret);
    expect(JSON.stringify(queryClient.getMutationCache().getAll().map((mutation) => mutation.state.data))).not.toContain(secret);

    await user.click(screen.getByRole('button', { name: 'Close dialog' }));
    expect(screen.queryByText(secret)).not.toBeInTheDocument();
  });

  it('requires confirmation before deactivating an endpoint', async () => {
    let active = true;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      if (url === '/webhooks' && method === 'GET') {
        return jsonResponse({ webhooks: [{ ...endpoint, active }] });
      }
      if (url === '/webhooks/1' && method === 'DELETE') {
        active = false;
        return jsonResponse({ ...endpoint, active });
      }
      return jsonResponse({ error: { code: 'not_found', message: 'unexpected request' } }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();
    renderWithProviders(<WebhooksPage />, new ApiClient('atlas_test_key'));

    await user.click(await screen.findByRole('button', { name: 'Deactivate' }));
    expect(screen.getByRole('dialog')).toHaveTextContent('Deactivate webhook endpoint?');
    expect(fetchMock.mock.calls.some(([, init]) => init?.method === 'DELETE')).toBe(false);

    await user.click(screen.getByRole('button', { name: 'Deactivate endpoint' }));

    expect(await screen.findByText('inactive')).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith('/webhooks/1', expect.objectContaining({ method: 'DELETE' }));
  });

  it('rotates a webhook secret and clears it from the UI when closed', async () => {
    const secret = 'whsec_rotated_secret_value_123456789';
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      if (url === '/webhooks' && method === 'GET') {
        return jsonResponse({ webhooks: [endpoint] });
      }
      if (url === '/webhooks/1/rotate-secret' && method === 'POST') {
        return jsonResponse({ ...endpoint, secret });
      }
      return jsonResponse({ error: { code: 'not_found', message: 'unexpected request' } }, 404);
    }));
    const user = userEvent.setup();
    renderWithProviders(<WebhooksPage />, new ApiClient('atlas_test_key'));

    await user.click(await screen.findByRole('button', { name: 'Rotate secret' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Rotate secret' }));

    expect(await screen.findByTestId('secret-value')).toHaveTextContent(secret);
    await user.click(screen.getByRole('button', { name: 'Close dialog' }));
    expect(screen.queryByText(secret)).not.toBeInTheDocument();
  });
});
