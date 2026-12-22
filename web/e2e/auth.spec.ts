import { adminRequest, expect, login, recordGeneratedSecret, test, uniqueName } from './fixtures';

interface ProvisionedKey {
  id: number;
  api_key: string;
}

async function createRoleKey(adminKey: string, role: 'reader' | 'writer'): Promise<ProvisionedKey> {
  const result = await adminRequest<ProvisionedKey>(adminKey, '/api-keys', {
    method: 'POST',
    body: { name: uniqueName(`auth-${role}`), role },
  });
  recordGeneratedSecret(result.data?.api_key ?? '');
  expect(result.status).toBe(201);
  expect(result.data.id).toBeGreaterThan(0);
  expect(result.data.api_key.startsWith('atlas_')).toBe(true);
  return result.data;
}

test.describe('administrator authentication', () => {
  test('logs in with a memory-only key by default', async ({ page, adminKey }) => {
    await login(page, adminKey);

    expect(await page.evaluate(() => localStorage.getItem('atlas.admin.apiKey') === null)).toBe(true);
    expect(await page.evaluate(() => sessionStorage.getItem('atlas.admin.apiKey') === null)).toBe(true);
    expect(await page.evaluate(() => document.cookie === '')).toBe(true);

    await page.reload();
    await expect(page).toHaveURL(/\/admin\/login$/);
  });

  test('optional sessionStorage survives reload and logout clears it', async ({ page, adminKey }) => {
    await login(page, adminKey, true);

    expect(await page.evaluate(() => (sessionStorage.getItem('atlas.admin.apiKey') ?? '').length)).toBeGreaterThan(20);
    expect(await page.evaluate(() => localStorage.getItem('atlas.admin.apiKey') === null)).toBe(true);

    await page.reload();
    await expect(page).toHaveURL(/\/admin\/records$/);
    await expect(page.getByRole('heading', { name: 'Records', exact: true })).toBeVisible();

    await page.getByRole('button', { name: 'Log out' }).click();
    await expect(page).toHaveURL(/\/admin\/login$/);
    expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
    expect(await page.evaluate(() => localStorage.length)).toBe(0);
  });

  test('rejects invalid, reader, and writer credentials', async ({ page, adminKey, cleanups }) => {
    await page.goto('/admin/login');
    await page.getByLabel('Administrator API key').fill('atlas_invalid');
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page.getByRole('alert')).toContainText('invalid or does not have administrator permission');

    const reader = await createRoleKey(adminKey, 'reader');
    cleanups.push(async () => {
      await adminRequest(adminKey, `/api-keys/${reader.id}`, { method: 'DELETE' });
    });
    await page.goto('/admin/login');
    await page.getByLabel('Administrator API key').fill(reader.api_key);
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page.getByRole('alert')).toContainText('invalid or does not have administrator permission');
    await expect(page).toHaveURL(/\/admin\/login$/);

    const writer = await createRoleKey(adminKey, 'writer');
    cleanups.push(async () => {
      await adminRequest(adminKey, `/api-keys/${writer.id}`, { method: 'DELETE' });
    });
    await page.goto('/admin/login');
    await page.getByLabel('Administrator API key').fill(writer.api_key);
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page.getByRole('alert')).toContainText('invalid or does not have administrator permission');
    await expect(page).toHaveURL(/\/admin\/login$/);
  });
});
