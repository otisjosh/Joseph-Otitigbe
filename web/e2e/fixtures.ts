import { expect, test as base, type Page } from '@playwright/test';
import { appendFileSync, readFileSync } from 'node:fs';

export const baseURL = process.env.ATLAS_E2E_BASE_URL ?? 'http://127.0.0.1:18080';

type Cleanup = () => Promise<void>;

let sequence = 0;

export function uniqueName(prefix: string): string {
  sequence += 1;
  const run = process.env.ATLAS_E2E_RUN_ID ?? String(Date.now());
  return `e2e-${prefix}-${run}-${sequence}`;
}

export function uniqueEmail(prefix: string): string {
  return `${uniqueName(prefix)}@example.test`;
}

function readAdminKey(): string {
  const file = process.env.ATLAS_E2E_ADMIN_KEY_FILE;
  if (!file) {
    throw new Error('ATLAS_E2E_ADMIN_KEY_FILE is required for browser E2E tests');
  }
  const key = readFileSync(file, 'utf8').trim();
  if (!key.startsWith('atlas_') || key.length < 20) {
    throw new Error('ATLAS_E2E_ADMIN_KEY_FILE does not contain a usable Atlas key');
  }
  return key;
}

export function recordGeneratedSecret(value: string): void {
  const file = process.env.ATLAS_E2E_SECRET_FILE;
  if (!file || value.length < 20) {
    return;
  }
  appendFileSync(file, `${value}\n`, { encoding: 'utf8', mode: 0o600 });
}

function recordGeneratedSecretsFromResponse(value: unknown): void {
  if (Array.isArray(value)) {
    for (const item of value) {
      recordGeneratedSecretsFromResponse(item);
    }
    return;
  }
  if (value === null || typeof value !== 'object') {
    return;
  }
  const record = value as Record<string, unknown>;
  for (const field of ['api_key', 'secret']) {
    const secret = record[field];
    if (typeof secret === 'string') {
      recordGeneratedSecret(secret);
    }
  }
}

export interface ApiRequestOptions {
  method?: string;
  body?: unknown;
  token?: string;
  headers?: Record<string, string>;
}

export interface ApiResult<T> {
  status: number;
  data: T;
  requestId: string | null;
}

export async function apiRequest<T = unknown>(
  path: string,
  options: ApiRequestOptions = {},
): Promise<ApiResult<T>> {
  const headers: Record<string, string> = {
    Accept: 'application/json',
    ...options.headers,
  };
  if (options.token) {
    headers.Authorization = `Bearer ${options.token}`;
  }
  if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json';
  }

  const response = await fetch(`${baseURL}${path}`, {
    method: options.method ?? 'GET',
    headers,
    body: options.body === undefined ? undefined : JSON.stringify(options.body),
    cache: 'no-store',
    redirect: 'manual',
  });
  const text = await response.text();
  let data: unknown;
  if (text !== '') {
    try {
      data = JSON.parse(text);
    } catch {
      data = undefined;
    }
  }

  recordGeneratedSecretsFromResponse(data);

  return {
    status: response.status,
    data: data as T,
    requestId: response.headers.get('x-request-id'),
  };
}

export async function adminRequest<T = unknown>(
  adminKey: string,
  path: string,
  options: Omit<ApiRequestOptions, 'token'> = {},
): Promise<ApiResult<T>> {
  return apiRequest<T>(path, { ...options, token: adminKey });
}

export async function login(page: Page, key: string, remember = false): Promise<void> {
  await page.goto('/admin/login');
  await page.getByLabel('Administrator API key').fill(key);
  if (remember) {
    await page.getByLabel('Remember for this tab only').check();
  }
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page).toHaveURL(/\/admin\/records$/);
  await expect(page.getByRole('heading', { name: 'Records', exact: true })).toBeVisible();
}

export async function closeSecretDialog(page: Page, title: string): Promise<string> {
  const dialog = page.getByRole('dialog', { name: title });
  await expect(dialog).toBeVisible();
  const secret = await dialog.getByTestId('secret-value').textContent();
  const value = secret ?? '';
  recordGeneratedSecret(value);
  expect(value.length).toBeGreaterThan(20);
  await dialog.getByRole('button', { name: 'Close', exact: true }).click();
  await expect(dialog).toBeHidden();
  return value;
}

export const test = base.extend<{ adminKey: string; cleanups: Cleanup[] }>({
  adminKey: async ({}, use) => {
    await use(readAdminKey());
  },
  cleanups: async ({}, use) => {
    const tasks: Cleanup[] = [];
    await use(tasks);
    for (const task of tasks.reverse()) {
      try {
        await task();
      } catch {
        // Cleanup is best effort; the disposable Compose volume is removed at the end of the run.
      }
    }
  },
});

export { expect };
