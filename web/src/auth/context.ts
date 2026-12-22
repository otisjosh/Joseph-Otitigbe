import { createContext } from 'react';
import type { ApiClient } from '../api/client';
import type { Role } from '../api/types';

export type AuthStatus = 'loading' | 'anonymous' | 'authenticated';

export interface AuthContextValue {
  status: AuthStatus;
  token: string | null;
  roles: Role[];
  api: ApiClient | null;
  login: (token: string, remember: boolean) => Promise<void>;
  logout: () => void;
}

export const AuthContext = createContext<AuthContextValue | null>(null);
