import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { App } from './App';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

describe('App routing', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
    window.history.replaceState({}, '', '/admin/records');
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('redirects anonymous visitors to the login screen', async () => {
    render(<App />);

    expect(await screen.findByRole('heading', { name: 'Atlas Admin' })).toBeInTheDocument();
    expect(screen.getByLabelText('Administrator API key')).toBeInTheDocument();
  });

  it('renders the authenticated layout and logs out', async () => {
    window.sessionStorage.setItem('atlas.admin.apiKey', 'atlas_test_key');
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === '/roles') {
        return jsonResponse([{ name: 'admin', description: 'Full access', permissions: ['records:read', 'records:write', 'keys:manage'] }]);
      }
      if (url.startsWith('/records')) {
        return jsonResponse({ records: [], next_cursor: null });
      }
      return jsonResponse({ error: { code: 'not_found', message: 'unexpected request' } }, 404);
    }));
    const user = userEvent.setup();
    render(<App />);

    expect(await screen.findByRole('heading', { name: 'Records' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'API keys' })).toBeInTheDocument();
    expect(await screen.findByText('No records yet')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Log out' }));
    expect(await screen.findByLabelText('Administrator API key')).toBeInTheDocument();
    expect(window.sessionStorage.getItem('atlas.admin.apiKey')).toBeNull();
  });
});
