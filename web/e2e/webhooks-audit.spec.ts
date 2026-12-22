import { adminRequest, closeSecretDialog, expect, login, test, uniqueEmail, uniqueName } from './fixtures';

interface WebhookList {
  webhooks: Array<{ id: number; name: string }>;
}

interface RecordList {
  records: Array<{ id: number }>;
}

async function removeEndpointByName(adminKey: string, name: string): Promise<void> {
  const result = await adminRequest<WebhookList>(adminKey, '/webhooks');
  if (result.status !== 200) {
    return;
  }
  for (const endpoint of result.data.webhooks) {
    if (endpoint.name === name) {
      await adminRequest(adminKey, `/webhooks/${endpoint.id}`, { method: 'DELETE' });
    }
  }
}

async function removeRecordsByEmail(adminKey: string, email: string): Promise<void> {
  const result = await adminRequest<RecordList>(adminKey, `/records?email=${encodeURIComponent(email)}&limit=100`);
  if (result.status !== 200) {
    return;
  }
  for (const record of result.data.records) {
    await adminRequest(adminKey, `/records/${record.id}`, { method: 'DELETE' });
  }
}

test.describe('webhook and audit workflows', () => {
  test.beforeEach(async ({ page, adminKey }) => {
    await login(page, adminKey, true);
  });

  test('creates, rotates, and deactivates a webhook endpoint', async ({ page, adminKey, cleanups }) => {
    const name = uniqueName('webhook');
    await page.goto('/admin/webhooks');
    await page.getByRole('button', { name: 'Create endpoint' }).click();
    const createDialog = page.getByRole('dialog', { name: 'Create webhook endpoint' });
    await createDialog.getByLabel('Name').fill(name);
    await createDialog.getByLabel('Destination URL').fill('https://8.8.8.8:9/hooks');
    await createDialog.getByRole('button', { name: 'Create endpoint' }).click();
    const originalSecret = await closeSecretDialog(page, 'Webhook endpoint created');

    const row = page.locator('tbody tr').filter({ hasText: name });
    await expect(row).toHaveCount(1);
    cleanups.push(async () => removeEndpointByName(adminKey, name));

    await row.getByRole('button', { name: 'Rotate secret' }).click();
    const rotateDialog = page.getByRole('dialog', { name: 'Rotate webhook signing secret?' });
    await rotateDialog.getByRole('button', { name: 'Rotate secret' }).click();
    const rotatedSecret = await closeSecretDialog(page, 'Webhook secret rotated');
    expect(rotatedSecret === originalSecret).toBe(false);

    await row.getByRole('button', { name: 'Deactivate' }).click();
    const deactivateDialog = page.getByRole('dialog', { name: 'Deactivate webhook endpoint?' });
    await deactivateDialog.getByRole('button', { name: 'Deactivate endpoint' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Webhook endpoint deactivated.' })).toBeVisible();
    await expect(row.getByText('inactive')).toBeVisible();
  });

  test('inspects and replays the deterministic failed delivery fixture', async ({ page }) => {
    const fixtureName = 'e2e-replay-fixture';

    await page.goto('/admin/webhooks');
    const row = page.locator('tbody tr').filter({ hasText: fixtureName });
    await expect(row).toHaveCount(1);
    await row.getByRole('link', { name: 'Deliveries' }).click();
    await expect(page).toHaveURL(/\/admin\/webhooks\/\d+$/);

    const deliveryRow = page.locator('tbody tr').filter({ hasText: 'e2e.manual' });
    await expect(deliveryRow).toHaveCount(1);
    await expect(deliveryRow.getByText('failed', { exact: true })).toBeVisible();
    await deliveryRow.getByRole('button', { name: 'Replay' }).click();
    const replayDialog = page.getByRole('dialog', { name: 'Replay delivery?' });
    await replayDialog.getByRole('button', { name: 'Replay delivery' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Delivery queued for replay.' })).toBeVisible();
  });

  test('shows record audit events and details', async ({ page, adminKey, cleanups }) => {
    const email = uniqueEmail('audit');
    const created = await adminRequest<{ id: number }>(adminKey, '/records', {
      method: 'POST',
      body: { name: uniqueName('audit-record'), email },
    });
    expect(created.status).toBe(201);
    cleanups.push(async () => removeRecordsByEmail(adminKey, email));

    await page.goto('/admin/audit');
    await page.getByLabel('Action').fill('record.created');
    await expect(page.getByRole('cell', { name: 'record.created' }).first()).toBeVisible();
    await page.getByRole('button', { name: 'View' }).first().click();
    const details = page.getByRole('dialog', { name: /Audit event #/ });
    await expect(details).toBeVisible();
    await expect(details.getByRole('heading', { name: 'Details' })).toBeVisible();
    await details.getByRole('button', { name: 'Close dialog' }).click();
  });
});
