import type { ReactElement, ReactNode } from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import type { ApiClient } from '../api/client';
import type { Role } from '../api/types';
import { AuthContext, type AuthContextValue } from '../auth/context';

export const adminRoles: Role[] = [
  {
    name: 'admin',
    description: 'Full access',
    permissions: ['records:read', 'records:write', 'keys:manage'],
  },
];

export function renderWithProviders(
  ui: ReactElement,
  api: ApiClient,
  { route = '/' }: { route?: string } = {},
) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false, gcTime: Infinity },
      mutations: { retry: false },
    },
  });
  const value: AuthContextValue = {
    status: 'authenticated',
    token: 'atlas_test_key',
    roles: adminRoles,
    api,
    login: async () => undefined,
    logout: () => undefined,
  };
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>
      <AuthContext.Provider value={value}>
        <MemoryRouter initialEntries={[route]}>{children}</MemoryRouter>
      </AuthContext.Provider>
    </QueryClientProvider>
  );
  return { queryClient, ...render(ui, { wrapper }) };
}
