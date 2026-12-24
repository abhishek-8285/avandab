import { expect, test } from '@playwright/test';
import { fulfillJson, injectAuth, mockApi, mockRealtime } from './helpers';

// Help & Support E2E: Profile → Support → create a ticket → list refresh.
// Asserts the POST body the app sends and that the returned ticket appears.

const TICKET = {
  ticket: 'TKT-E2E-1001',
  subject: 'Settlement not received',
  category: 'payment',
  message: 'My settlement for trip TRP-E2E-0001 is missing.',
  status: 'pending',
  created_at: '2026-12-22T10:00:00Z',
};

test('creates a ticket from Profile and refreshes the ticket list', async ({ page }) => {
  const posts: unknown[] = [];
  let tickets: unknown[] = [];

  await mockApi(page, async ({ path, method, route }) => {
    if (path === '/api/v1/drivers/me') {
      await fulfillJson(route, {
        driver_id: 'drv_e2e_001',
        name: 'E2E Driver',
        phone: '9876543210',
        status: 'active',
        vehicle_plate: 'MH12AB1234',
      });
      return true;
    }
    if (path === '/api/v1/drivers/me/support/tickets' && method === 'GET') {
      await fulfillJson(route, { tickets });
      return true;
    }
    if (path === '/api/v1/drivers/me/support/tickets' && method === 'POST') {
      posts.push(route.request().postDataJSON());
      tickets = [TICKET];
      await fulfillJson(route, { ticket: TICKET.ticket }, 201);
      return true;
    }
    return false;
  });

  await mockRealtime(page);
  await injectAuth(page);
  await page.goto('/');
  await expect(page.getByText('TRIPS', { exact: true })).toBeVisible({ timeout: 15000 });

  // Profile → Help & Support.
  await page.getByLabel('Settings & Profile').first().click();
  await expect(page.getByText('HELP & SUPPORT', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Help & Support' }).click();

  // Empty list first.
  await expect(page.getByText('No requests yet.')).toBeVisible();

  // Fill the form and pick a category chip.
  await page.getByLabel('SUBJECT').fill('Settlement not received');
  await page.getByRole('radio', { name: 'Payment' }).click();
  await page.getByLabel('MESSAGE').fill('My settlement for trip TRP-E2E-0001 is missing.');
  await page.getByRole('button', { name: 'Submit request' }).click();

  // The exact POST contract.
  await expect.poll(() => posts.length).toBe(1);
  expect(posts[0]).toEqual({
    subject: 'Settlement not received',
    category: 'payment',
    message: 'My settlement for trip TRP-E2E-0001 is missing.',
  });

  // The list refetched and shows the ticket returned by the backend.
  await expect(page.getByText(TICKET.subject)).toBeVisible();
  await expect(page.getByText(/TKT-E2E-1001 ·/)).toBeVisible();
  await expect(page.getByText('PENDING')).toBeVisible();
  await expect(page.getByText('No requests yet.')).toHaveCount(0);
});
