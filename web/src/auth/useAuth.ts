import { useContext } from 'react';
import type { ApiClient } from '../api/client';
import { AuthContext, type AuthContextValue } from './context';

export function useAuth(): AuthContextValue {
  const value = useContext(AuthContext);
  if (value === null) {
    throw new Error('useAuth must be used inside AuthProvider');
  }
  return value;
}

export function useApi(): ApiClient {
  const { api } = useAuth();
  if (api === null) {
    throw new Error('API client is unavailable without an authenticated session');
  }
  return api;
}
