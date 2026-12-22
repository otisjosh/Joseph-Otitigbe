import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { ApiClient } from '../api/client';
import type { Role } from '../api/types';
import { AuthContext, type AuthContextValue, type AuthStatus } from './context';

const SESSION_TOKEN_KEY = 'atlas.admin.apiKey';
const IDLE_TIMEOUT_MS = 15 * 60 * 1000;

export function AuthProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const [initial] = useState(() => {
    const stored = readSessionToken();
    return { token: stored, status: stored === null ? 'anonymous' : 'loading' } as const;
  });
  const [status, setStatus] = useState<AuthStatus>(initial.status);
  const [token, setToken] = useState<string | null>(initial.token);
  const [roles, setRoles] = useState<Role[]>([]);

  const logout = useCallback(() => {
    clearSessionToken();
    queryClient.clear();
    setToken(null);
    setRoles([]);
    setStatus('anonymous');
  }, [queryClient]);

  useEffect(() => {
    if (token === null || status !== 'loading') {
      return;
    }
    let cancelled = false;
    new ApiClient(token)
      .listRoles()
      .then((nextRoles) => {
        if (cancelled) {
          return;
        }
        setRoles(nextRoles);
        setStatus('authenticated');
      })
      .catch(() => {
        clearSessionToken();
        queryClient.clear();
        if (!cancelled) {
          setToken(null);
          setStatus('anonymous');
        }
      });
    return () => {
      cancelled = true;
    };
  }, [token, status, queryClient]);

  const login = useCallback(async (nextToken: string, remember: boolean) => {
    const trimmed = nextToken.trim();
    if (trimmed === '') {
      throw new Error('Enter an administrator API key.');
    }
    const nextRoles = await new ApiClient(trimmed).listRoles();
    queryClient.clear();
    setToken(trimmed);
    setRoles(nextRoles);
    setStatus('authenticated');
    if (remember) {
      writeSessionToken(trimmed);
    } else {
      clearSessionToken();
    }
  }, [queryClient]);

  const api = useMemo(
    () => (token === null ? null : new ApiClient(token, logout)),
    [token, logout],
  );

  useEffect(() => {
    if (token === null) {
      return;
    }
    let timer = window.setTimeout(logout, IDLE_TIMEOUT_MS);
    const reset = () => {
      window.clearTimeout(timer);
      timer = window.setTimeout(logout, IDLE_TIMEOUT_MS);
    };
    window.addEventListener('pointerdown', reset);
    window.addEventListener('keydown', reset);
    return () => {
      window.clearTimeout(timer);
      window.removeEventListener('pointerdown', reset);
      window.removeEventListener('keydown', reset);
    };
  }, [token, logout]);

  const value = useMemo<AuthContextValue>(
    () => ({ status, token, roles, api, login, logout }),
    [status, token, roles, api, login, logout],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}


function readSessionToken(): string | null {
  try {
    return window.sessionStorage.getItem(SESSION_TOKEN_KEY);
  } catch {
    return null;
  }
}

function writeSessionToken(token: string): void {
  try {
    window.sessionStorage.setItem(SESSION_TOKEN_KEY, token);
  } catch {
    // Session storage can be unavailable in hardened or private browser modes.
  }
}

function clearSessionToken(): void {
  try {
    window.sessionStorage.removeItem(SESSION_TOKEN_KEY);
  } catch {
    // Nothing else to clear when storage is unavailable.
  }
}
