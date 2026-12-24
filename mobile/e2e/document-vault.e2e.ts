import path from 'node:path';
import { expect, test } from '@playwright/test';
import { fulfillJson, injectAuth, mockApi, mockRealtime } from './helpers';

// Document Vault E2E: reachable from Profile, lists every upload category and
// drives a real upload through the browser file input to UPLOADED.

test('opens the Document Vault from Profile and lists the upload categories', async ({ page }) => {
  await mockApi(page);
  await mockRealtime(page);
  await injectAuth(page);
  await page.goto('/');
  await expect(page.getByText('TRIPS', { exact: true })).toBeVisible({ timeout: 15000 });

  await page.getByLabel('Settings & Profile').first().click();
  await expect(page.getByText('HELP & SUPPORT', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Document Vault' }).click();

  // All 11 document categories render as cards, each with both capture actions.
  await expect(page.getByText('Driving Licence (Front)')).toBeVisible();
  await expect(page.getByText('Aadhaar (Front)')).toBeVisible();
  await expect(page.getByText('PAN Card')).toBeVisible();
  await expect(page.getByText('Vehicle Insurance')).toBeVisible();
  await expect(page.getByText('PUC Certificate')).toBeVisible();
  await expect(page.getByText('PENDING', { exact: true })).toHaveCount(11);
  await expect(page.getByText('Upload File')).toHaveCount(11);
  await expect(page.getByText('Camera Scan')).toHaveCount(11);
});

test('uploads a document through the file input and shows UPLOADED', async ({ page }) => {
  const posts: { body: Buffer | null; contentType: string }[] = [];
  await mockApi(page, async ({ path: apiPath, method, route }) => {
    if (apiPath === '/api/v1/drivers/me/documents' && method === 'POST') {
      posts.push({
        body: route.request().postDataBuffer(),
        contentType: route.request().headers()['content-type'] ?? '',
      });
      await fulfillJson(route, { document_id: 'doc_e2e_1', storage_key: 'docs/e2e/1' }, 201);
      return true;
    }
    return false;
  });
  await mockRealtime(page);
  await injectAuth(page);
  await page.goto('/');
  await expect(page.getByText('TRIPS', { exact: true })).toBeVisible({ timeout: 15000 });

  await page.getByLabel('Settings & Profile').first().click();
  await page.getByRole('button', { name: 'Document Vault' }).click();

  // The picker opens a hidden <input type=file> and cancels it when nothing
  // listens for the chooser, so drive it through Playwright's filechooser event.
  const [chooser] = await Promise.all([
    page.waitForEvent('filechooser'),
    page.getByRole('button', { name: 'Upload File' }).first().click(),
  ]);
  await chooser.setFiles(path.join(__dirname, 'fixtures', 'sample-doc.png'));

  // capture -> compress -> hash -> queue -> multipart POST -> server 201.
  await expect(page.getByText('UPLOADED', { exact: true })).toHaveCount(1, { timeout: 15000 });
  await expect(page.getByText('PENDING', { exact: true })).toHaveCount(10);

  expect(posts).toHaveLength(1);
  const [post] = posts;
  expect(post.contentType).toContain('multipart/form-data');
  const body = post.body?.toString('latin1') ?? '';
  expect(body).toContain('name="document_type"');
  expect(body).toContain('dl_front');
  expect(body).toContain('name="client_hash"');
  expect(body).toContain('name="upload_id"');
  expect(body).toMatch(/name="file"; filename="document\.jpg"/);
  // The file part carries the real re-encoded JPEG bytes, not an empty stub.
  expect(body).toContain('\xff\xd8\xff');
});
