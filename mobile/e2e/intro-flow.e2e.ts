import { expect, test } from '@playwright/test';
import { mockApi, mockRealtime } from './helpers';

// The intro pages were unreachable until they got an entry point on Login.
// This drives them for real: Login -> Get Started -> Onboarding -> Booking -> Login.
test('intro flow: About Avandab -> onboarding slides -> back to sign in', async ({ page }) => {
  await mockApi(page);
  await mockRealtime(page);
  await page.goto('/');

  await expect(page.getByText('SIGN IN')).toBeVisible({ timeout: 15000 });

  await page.getByRole('button', { name: 'See what the Avandab driver app does' }).click();
  await expect(page.getByText('JOIN THE FLEET')).toBeVisible();

  await page.getByText('GET STARTED').click();
  await expect(page.getByText('ONBOARDING · 01/02')).toBeVisible();

  await page.getByText('NEXT').click();
  await expect(page.getByText('ONBOARDING · 02/02')).toBeVisible();

  await page.getByText('FINISH').click();
  await expect(page.getByText('SIGN IN')).toBeVisible();
});

test('intro can be skipped from the first slide', async ({ page }) => {
  await mockApi(page);
  await mockRealtime(page);
  await page.goto('/');

  await expect(page.getByText('SIGN IN')).toBeVisible({ timeout: 15000 });
  await page.getByRole('button', { name: 'See what the Avandab driver app does' }).click();
  await page.getByText('GET STARTED').click();
  await page.getByText('SKIP').click();

  await expect(page.getByText('SIGN IN')).toBeVisible();
});
