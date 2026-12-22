import { adminRequest, apiRequest, closeSecretDialog, expect, login, test, uniqueName } from './fixtures';

interface KeyList {
  id: number;
  name: string;
}

function futureLocalDateTime(): string {
  return new Date(Date.now() + 24 * 60 * 60 * 1000).toISOString().slice(0, 16);
}

async function revokeKeysByName(adminKey: string, name: string): Promise<void> {
  const listed = await adminRequest<KeyList[]>(adminKey, '/api-keys?limit=500');
  if (listed.status !== 200) {
    return;
  }
  for (const key of listed.data) {
    if (key.name === name) {
      await adminRequest(adminKey, `/api-keys/${key.id}`, { method: 'DELETE' });
    }
  }
}

test.describe('API key workflows', () => {
  test('creates, changes role, updates expiry, rotates, and revokes a key', async ({ page, adminKey, cleanups }) => {
    await login(page, adminKey, true);
    await page.goto('/admin/keys');

    const name = uniqueName('key');
    await page.getByRole('button', { name: 'Create API key' }).click();
    const createDialog = page.getByRole('dialog', { name: 'Create API key' });
    await createDialog.getByLabel('Key name').fill(name);
    await createDialog.getByLabel('Role').selectOption('reader');
    await createDialog.getByRole('button', { name: 'Create key' }).click();
    const originalSecret = await closeSecretDialog(page, 'API key created');

    const row = page.locator('tbody tr').filter({ hasText: name });
    await expect(row).toHaveCount(1);
    cleanups.push(async () => revokeKeysByName(adminKey, name));

    await row.getByRole('button', { name: 'Role' }).click();
    const roleDialog = page.getByRole('dialog', { name: 'Change API key role' });
    await roleDialog.getByLabel('Role').selectOption('writer');
    await roleDialog.getByRole('button', { name: 'Save role' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'API key role updated.' })).toBeVisible();
    await expect(row.getByText('writer')).toBeVisible();

    await row.getByRole('button', { name: 'Expiry' }).click();
    const expiryDialog = page.getByRole('dialog', { name: 'Update API key expiry' });
    await expiryDialog.getByRole('textbox', { name: 'Expiry' }).fill(futureLocalDateTime());
    await expiryDialog.getByRole('button', { name: 'Save expiry' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'API key expiry updated.' })).toBeVisible();
    await expect(row.locator('td[data-label="Expires"]')).not.toHaveText('Never');

    await row.getByRole('button', { name: 'Expiry' }).click();
    const clearExpiryDialog = page.getByRole('dialog', { name: 'Update API key expiry' });
    await clearExpiryDialog.getByLabel('Remove the expiry').check();
    await clearExpiryDialog.getByRole('button', { name: 'Save expiry' }).click();
    await expect(row.locator('td[data-label="Expires"]')).toHaveText('Never');

    await row.getByRole('button', { name: 'Rotate' }).click();
    const rotateDialog = page.getByRole('dialog', { name: 'Rotate API key?' });
    await rotateDialog.getByRole('button', { name: 'Rotate key' }).click();
    const rotatedSecret = await closeSecretDialog(page, 'API key rotated');
    expect(rotatedSecret === originalSecret).toBe(false);

    expect((await apiRequest('/records', { token: originalSecret })).status).toBe(401);
    expect((await apiRequest('/records', { token: rotatedSecret })).status).toBe(200);

    await row.getByRole('button', { name: 'Revoke' }).click();
    const revokeDialog = page.getByRole('dialog', { name: 'Revoke API key?' });
    await revokeDialog.getByRole('button', { name: 'Revoke key' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'API key revoked.' })).toBeVisible();
    expect((await apiRequest('/records', { token: rotatedSecret })).status).toBe(401);
  });
});
