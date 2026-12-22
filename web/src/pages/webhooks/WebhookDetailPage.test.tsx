import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Route, Routes } from 'react-router-dom';
import { ApiClient } from '../../api/client';
import type { WebhookDelivery, WebhookEndpoint } from '../../api/types';
import { renderWithProviders } from '../../test/render';
import { WebhookDetailPage } from './WebhookDetailPage';

const endpoint: WebhookEndpoint = {
  id: 1,
  name: 'Billing sync',
  url: 'https://example.com/hooks/atlas',
  event_types: ['record.created'],
  active: true,
  created_at: '2026-01-01T12:00:00Z',
  updated_at: '2026-01-01T12:00:00Z',
};

const delivery: WebhookDelivery = {
  id: 5,
  endpoint_id: 1,
  event_id: 'evt_123',
  event_type: 'record.created',
  status: 'failed',
  attempts: 3,
  next_attempt_at: '2026-01-01T12:05:00Z',
  last_error: 'connection refused',
  created_at: '2026-01-01T12:00:00Z',
  updated_at: '2026-01-01T12:01:00Z',
  delivered_at: null,
};

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

describe('WebhookDetailPage', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('shows deliveries and requires confirmation to replay one', async () => {
    let replayed = false;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      if (url === '/webhooks/1' && method === 'GET') {
        return jsonResponse(endpoint);
      }
      if (url.startsWith('/webhooks/1/deliveries') && method === 'GET') {
        return jsonResponse({ deliveries: [{ ...delivery, status: replayed ? 'pending' : 'failed' }] });
      }
      if (url === '/webhooks/1/deliveries/5/replay' && method === 'POST') {
        replayed = true;
        return jsonResponse({ ...delivery, status: 'pending' });
      }
      return jsonResponse({ error: { code: 'not_found', message: 'unexpected request' } }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();
    renderWithProviders(
      <Routes>
        <Route path="/webhooks/:id" element={<WebhookDetailPage />} />
      </Routes>,
      new ApiClient('atlas_test_key'),
      { route: '/webhooks/1' },
    );

    expect(await screen.findByText('Billing sync')).toBeInTheDocument();
    expect(await screen.findByText('failed')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Replay' }));

    expect(screen.getByRole('dialog')).toHaveTextContent('Replay delivery?');
    expect(fetchMock.mock.calls.some(([, init]) => init?.method === 'POST')).toBe(false);
    await user.click(screen.getByRole('button', { name: 'Replay delivery' }));

    expect(await screen.findByText('pending')).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith(
      '/webhooks/1/deliveries/5/replay',
      expect.objectContaining({ method: 'POST' }),
    );
  });
});
