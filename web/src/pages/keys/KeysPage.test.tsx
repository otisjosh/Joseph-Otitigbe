import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ApiClient } from '../../api/client';
import type { APIKeyMetadata } from '../../api/types';
import { renderWithProviders } from '../../test/render';
import { KeysPage } from './KeysPage';

const keyMetadata: APIKeyMetadata = {
  id: 1,
  public_id: 'ak_live_1',
  name: 'Deploy bot',
  role: 'writer',
  created_at: '2026-01-01T12:00:00Z',
  expires_at: null,
};

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function mockRoutes(secret: string, keys: APIKeyMetadata[] = []) {
  return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const method = init?.method ?? 'GET';
    if (url.startsWith('/api-keys') && method === 'GET') {
      return jsonResponse(keys);
    }
    if (url === '/api-keys' && method === 'POST') {
      return jsonResponse({ ...keyMetadata, api_key: secret }, 201);
    }
    if (url === '/api-keys/1/rotate' && method === 'POST') {
      return jsonResponse({ ...keyMetadata, api_key: secret }, 200);
    }
    return jsonResponse({ error: { code: 'not_found', message: `unexpected ${method} ${url}` } }, 404);
  });
}

describe('KeysPage secret handling', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
    window.localStorage.clear();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('shows a created secret once and keeps it out of caches and storage', async () => {
    const secret = 'atlas_created_secret_value_123456';
    vi.stubGlobal('fetch', mockRoutes(secret));
    const user = userEvent.setup();
    const { queryClient } = renderWithProviders(<KeysPage />, new ApiClient('atlas_test_key'));

    await user.click(await screen.findByRole('button', { name: 'Create API key' }));
    await user.type(screen.getByLabelText('Key name'), 'Deploy bot');
    await user.click(screen.getByRole('button', { name: 'Create key' }));

    expect(await screen.findByTestId('secret-value')).toHaveTextContent(secret);
    expect(JSON.stringify(queryClient.getQueryCache().getAll().map((query) => query.state.data))).not.toContain(secret);
    expect(JSON.stringify(queryClient.getMutationCache().getAll().map((mutation) => mutation.state.data))).not.toContain(secret);
    expect(window.sessionStorage.getItem('atlas.admin.apiKey')).toBeNull();
    expect(JSON.stringify(window.localStorage)).not.toContain(secret);

    await user.click(screen.getByRole('button', { name: 'Close dialog' }));
    expect(screen.queryByText(secret)).not.toBeInTheDocument();
    expect(JSON.stringify(window.sessionStorage)).not.toContain(secret);
  });


  it('changes an active key role and clears its expiry', async () => {
    const expiring = { ...keyMetadata, expires_at: '2027-01-01T00:00:00Z' };
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      if (url.startsWith('/api-keys') && method === 'GET') {
        return jsonResponse([expiring]);
      }
      if (url === '/api-keys/1/role' && method === 'PATCH') {
        return jsonResponse({ ...expiring, role: 'writer' });
      }
      if (url === '/api-keys/1/expiry' && method === 'PATCH') {
        return jsonResponse({ ...expiring, expires_at: null });
      }
      return jsonResponse({ error: { code: 'not_found', message: 'unexpected request' } }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();
    renderWithProviders(<KeysPage />, new ApiClient('atlas_test_key'));

    await user.click(await screen.findByRole('button', { name: 'Role' }));
    let dialog = await screen.findByRole('dialog');
    await user.selectOptions(within(dialog).getByLabelText('Role'), 'writer');
    await user.click(within(dialog).getByRole('button', { name: 'Save role' }));
    await waitFor(() => expect(fetchMock.mock.calls.some(([input, init]) => String(input) === '/api-keys/1/role' && init?.method === 'PATCH')).toBe(true));

    await user.click(await screen.findByRole('button', { name: 'Expiry' }));
    dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByLabelText('Remove the expiry'));
    await user.click(within(dialog).getByRole('button', { name: 'Save expiry' }));

    await waitFor(() => expect(fetchMock.mock.calls.some(([input, init]) => String(input) === '/api-keys/1/expiry' && init?.method === 'PATCH' && init.body === JSON.stringify({ expires_at: null }))).toBe(true));
  });

  it('rotates a key, displays the replacement once, and never caches it', async () => {
    const secret = 'atlas_rotated_secret_value_123456';
    vi.stubGlobal('fetch', mockRoutes(secret, [keyMetadata]));
    const user = userEvent.setup();
    const { queryClient } = renderWithProviders(<KeysPage />, new ApiClient('atlas_test_key'));

    await user.click(await screen.findByRole('button', { name: 'Rotate' }));
    await user.click(screen.getByRole('button', { name: 'Rotate key' }));

    expect(await screen.findByTestId('secret-value')).toHaveTextContent(secret);
    expect(JSON.stringify(queryClient.getQueryCache().getAll().map((query) => query.state.data))).not.toContain(secret);
    expect(JSON.stringify(queryClient.getMutationCache().getAll().map((mutation) => mutation.state.data))).not.toContain(secret);

    await user.click(screen.getByRole('button', { name: 'Close dialog' }));
    expect(screen.queryByText(secret)).not.toBeInTheDocument();
  });
});
