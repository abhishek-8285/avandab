import { expect, test } from '@playwright/test';
import { DRIVER_ID, fulfillJson, injectAuth, mockApi, mockRealtime } from './helpers';

// Dispatch offers E2E: GET /drivers/me/offers renders a card, Accept posts an
// ACCEPT_OFFER command carrying the offer id, and the card leaves the list.

const OFFER = {
  id: 'off_e2e_001',
  booking_id: 'bk_e2e_0001',
  driver_id: DRIVER_ID,
  vehicle_id: 'veh_e2e_001',
  status: 'offered',
  offered_at: '2026-12-22T09:00:00Z',
  expires_at: '2026-12-22T09:30:00Z',
  origin: 'Pune Warehouse',
  destination: 'Mumbai Hub',
  cargo_type: 'FMCG',
  payout: 12500,
};

test('accepts a dispatch offer and posts the ACCEPT_OFFER command', async ({ page }) => {
  const commands: { command_id?: string; type?: string; payload?: { offer_id?: string } }[] = [];
  let offersServed = 0;

  await mockApi(page, async ({ path, method, route }) => {
    if (path === '/api/v1/drivers/me/offers' && method === 'GET') {
      // First fetch shows the offer; the refetch after accepting is empty.
      const body = offersServed === 0 ? [OFFER] : [];
      offersServed += 1;
      await fulfillJson(route, body);
      return true;
    }
    if (path === '/api/v1/drivers/me/commands' && method === 'POST') {
      commands.push(route.request().postDataJSON());
      await fulfillJson(route, { success: true });
      return true;
    }
    return false;
  });

  await mockRealtime(page);
  await injectAuth(page);
  await page.goto('/');
  await expect(page.getByText('TRIPS', { exact: true })).toBeVisible({ timeout: 15000 });

  await page.getByText('DISPATCH', { exact: true }).click();

  // Offer card renders the mocked offer.
  await expect(page.getByText('NEW DISPATCH OFFER')).toBeVisible();
  await expect(page.getByText('Pune Warehouse')).toBeVisible();
  await expect(page.getByText('Mumbai Hub')).toBeVisible();
  await expect(page.getByText('#bk_e2e_0')).toBeVisible();

  await page.getByText('Accept Dispatch').click();

  // Command POST carries ACCEPT_OFFER with the offer id.
  await expect.poll(() => commands.length).toBe(1);
  expect(commands[0].type).toBe('ACCEPT_OFFER');
  expect(commands[0].payload?.offer_id).toBe(OFFER.id);
  expect(typeof commands[0].command_id).toBe('string');

  // Optimistic removal + refetch: the card is gone.
  await expect(page.getByText('NEW DISPATCH OFFER')).toHaveCount(0);
});
