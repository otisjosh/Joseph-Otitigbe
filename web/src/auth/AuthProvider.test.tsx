import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AuthProvider } from './AuthProvider';
import { LoginPage } from '../pages/LoginPage';
import { useAuth } from './useAuth';

function renderLogin() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={['/login']}>
        <AuthProvider>
          <Routes>
            <Route path="/login" element={<LoginPage />} />
            <Route path="/records" element={<h1>Records destination</h1>} />
          </Routes>
        </AuthProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function rolesResponse() {
  return new Response(JSON.stringify([
    { name: 'admin', description: 'Full access', permissions: ['records:read', 'records:write', 'keys:manage'] },
  ]), { status: 200, headers: { 'Content-Type': 'application/json' } });
}

describe('AuthProvider and login', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('rejects an invalid administrator key without persisting it', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ error: { code: 'unauthorized', message: 'invalid key' } }), {
        status: 401,
        headers: { 'Content-Type': 'application/json' },
      }),
    ));
    const user = userEvent.setup();
    renderLogin();

    await user.type(screen.getByLabelText('Administrator API key'), 'atlas_wrong');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('invalid or does not have administrator permission');
    expect(window.sessionStorage.getItem('atlas.admin.apiKey')).toBeNull();
  });

  it('rejects a non-admin key with a permission error', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ error: { code: 'forbidden', message: 'admin role required' } }), {
        status: 403,
        headers: { 'Content-Type': 'application/json' },
      }),
    ));
    const user = userEvent.setup();
    renderLogin();

    await user.type(screen.getByLabelText('Administrator API key'), 'atlas_reader');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('invalid or does not have administrator permission');
    expect(window.sessionStorage.getItem('atlas.admin.apiKey')).toBeNull();
  });

  it('keeps a valid key in memory by default', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(rolesResponse()));
    const user = userEvent.setup();
    renderLogin();

    await user.type(screen.getByLabelText('Administrator API key'), 'atlas_valid');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    expect(await screen.findByText('Records destination')).toBeInTheDocument();
    expect(window.sessionStorage.getItem('atlas.admin.apiKey')).toBeNull();
  });

  it('stores a valid key in sessionStorage only when explicitly requested', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(rolesResponse()));
    const user = userEvent.setup();
    renderLogin();

    await user.type(screen.getByLabelText('Administrator API key'), 'atlas_valid');
    await user.click(screen.getByLabelText('Remember for this tab only'));
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    expect(await screen.findByText('Records destination')).toBeInTheDocument();
    expect(window.sessionStorage.getItem('atlas.admin.apiKey')).toBe('atlas_valid');
  });

  it('clears cached data when restoring a stored session', async () => {
    window.sessionStorage.setItem('atlas.admin.apiKey', 'atlas_stored');
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(rolesResponse()));

    function StatusHarness() {
      const { status } = useAuth();
      return <p>{status}</p>;
    }

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(['records'], { records: [{ id: 1 }] });
    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <AuthProvider>
            <StatusHarness />
          </AuthProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    expect(await screen.findByText('authenticated')).toBeInTheDocument();
    expect(queryClient.getQueryCache().getAll()).toHaveLength(0);
  });

  it('clears a restored session token on logout', async () => {
    window.sessionStorage.setItem('atlas.admin.apiKey', 'atlas_stored');
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(rolesResponse()));
    const user = userEvent.setup();

    function LogoutHarness() {
      const { logout } = useAuth();
      return <button type="button" onClick={logout}>Log out</button>;
    }

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(['records'], { records: [{ id: 1 }] });
    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <AuthProvider>
            <LogoutHarness />
          </AuthProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await user.click(await screen.findByRole('button', { name: 'Log out' }));
    expect(window.sessionStorage.getItem('atlas.admin.apiKey')).toBeNull();
    expect(queryClient.getQueryCache().getAll()).toHaveLength(0);
  });
});
