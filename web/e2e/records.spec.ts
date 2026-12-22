import { adminRequest, expect, login, test, uniqueEmail, uniqueName } from './fixtures';

interface RecordPage {
  records: Array<{ id: number; name: string; email: string }>;
}

interface BulkRecords {
  records: Array<{ id: number }>;
}

async function removeRecordsByEmail(adminKey: string, email: string): Promise<void> {
  const result = await adminRequest<RecordPage>(adminKey, `/records?email=${encodeURIComponent(email)}&limit=100`);
  if (result.status !== 200) {
    return;
  }
  for (const record of result.data.records) {
    await adminRequest(adminKey, `/records/${record.id}`, { method: 'DELETE' });
  }
}

test.describe('record workflows', () => {
  test.beforeEach(async ({ page, adminKey }) => {
    await login(page, adminKey, true);
  });

  test('creates, searches, edits, and deletes a record', async ({ page, adminKey, cleanups }) => {
    const name = uniqueName('record');
    const updatedName = `${name}-updated`;
    const email = uniqueEmail('record');

    await page.getByRole('button', { name: 'Create record' }).click();
    const createDialog = page.getByRole('dialog', { name: 'Create record' });
    await createDialog.getByLabel('Name').fill(name);
    await createDialog.getByLabel('Email').fill(email);
    await createDialog.getByRole('button', { name: 'Create record' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Record created.' })).toBeVisible();

    cleanups.push(async () => removeRecordsByEmail(adminKey, email));

    await page.getByLabel('Search records').fill(email);
    const row = page.locator('tbody tr').filter({ hasText: name });
    await expect(row).toHaveCount(1);

    await row.getByRole('button', { name: 'Edit' }).click();
    const editDialog = page.getByRole('dialog', { name: 'Edit record' });
    await editDialog.getByLabel('Name').fill(updatedName);
    await editDialog.getByRole('button', { name: 'Save changes' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Record updated.' })).toBeVisible();
    await expect(page.locator('tbody tr').filter({ hasText: updatedName })).toHaveCount(1);

    const updatedRow = page.locator('tbody tr').filter({ hasText: updatedName });
    await updatedRow.getByRole('button', { name: 'Delete' }).click();
    const deleteDialog = page.getByRole('dialog', { name: 'Delete record?' });
    await deleteDialog.getByRole('button', { name: 'Delete record' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Record deleted.' })).toBeVisible();
    await expect(page.locator('tbody tr').filter({ hasText: updatedName })).toHaveCount(0);
  });

  test('rejects a duplicate without creating a partial record', async ({ page, adminKey, cleanups }) => {
    const name = uniqueName('duplicate');
    const email = uniqueEmail('duplicate');
    const existing = await adminRequest<{ id: number }>(adminKey, '/records', {
      method: 'POST',
      body: { name, email },
    });
    expect(existing.status).toBe(201);
    cleanups.push(async () => removeRecordsByEmail(adminKey, email));

    await page.goto('/admin/records');
    await page.getByRole('button', { name: 'Create record' }).click();
    const dialog = page.getByRole('dialog', { name: 'Create record' });
    await dialog.getByLabel('Name').fill(`${name}-duplicate`);
    await dialog.getByLabel('Email').fill(email);
    await dialog.getByRole('button', { name: 'Create record' }).click();
    await expect(dialog.getByRole('alert')).toBeVisible();
    await dialog.getByRole('button', { name: 'Cancel' }).click();

    await page.getByLabel('Search records').fill(email);
    await expect(page.locator('tbody tr').filter({ hasText: name })).toHaveCount(1);
  });

  test('paginates search results with the next and previous controls', async ({ page, adminKey, cleanups }) => {
    const prefix = uniqueName('page');
    const records = Array.from({ length: 12 }, (_, index) => ({
      name: `${prefix}-${String(index).padStart(2, '0')}`,
      email: `${prefix}-${String(index).padStart(2, '0')}@example.test`,
    }));
    const created = await adminRequest<BulkRecords>(adminKey, '/records/bulk', {
      method: 'POST',
      body: { records },
    });
    expect(created.status).toBe(201);
    expect(created.data.records.length).toBe(12);
    cleanups.push(async () => {
      for (const record of created.data.records) {
        await adminRequest(adminKey, `/records/${record.id}`, { method: 'DELETE' });
      }
    });

    await page.goto('/admin/records');
    await page.getByLabel('Search records').fill(prefix);
    await page.getByLabel('Rows').selectOption('10');
    await expect(page.locator('tbody tr')).toHaveCount(10);
    await expect(page.getByRole('button', { name: 'Next' })).toBeEnabled();
    await page.getByRole('button', { name: 'Next' }).click();
    await expect(page.locator('tbody tr')).toHaveCount(2);
    await expect(page.getByRole('button', { name: 'Previous' })).toBeEnabled();
    await page.getByRole('button', { name: 'Previous' }).click();
    await expect(page.locator('tbody tr')).toHaveCount(10);
  });
});
