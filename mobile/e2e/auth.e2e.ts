import { expect, test } from '@playwright/test';
import { mockApi } from './helpers';

// Auth E2E: a rejected login must surface the server error and leave no
// session behind (no auth_token / auth_user in the web secure-store shim).

test('invalid credentials show the error state and store no session', async ({ page }) => {
  const attempts: unknown[] = [];

  await mockApi(page, async ({ path, method, route }) => {
    if (path === '/api/v1/auth/token' && method === 'POST') {
      attempts.push(route.request().postDataJSON());
      await route.fulfill({
        status: 401,
        contentType: 'text/plain',
        body: 'Invalid credentials',
      });
      return true;
    }
    return false;
  });

  await page.goto('/');
  await expect(page.getByText('SIGN IN')).toBeVisible({ timeout: 15000 });

  await page.getByRole('textbox', { name: 'Email' }).fill('wrong@avandab.com');
  await page.getByRole('textbox', { name: 'Password' }).fill('not-the-password');
  await page.getByRole('button', { name: 'Enter duty' }).click();

  // Server error text is rendered in the form error slot.
  await expect(page.getByText('Invalid credentials')).toBeVisible();

  // Exactly one attempt, carrying what the driver typed.
  await expect.poll(() => attempts.length).toBe(1);
  expect(attempts[0]).toEqual({ email: 'wrong@avandab.com', password: 'not-the-password' });

  // No session was persisted and the auth screen is still showing.
  const session = await page.evaluate(() => ({
    token: window.localStorage.getItem('auth_token'),
    user: window.localStorage.getItem('auth_user'),
  }));
  expect(session).toEqual({ token: null, user: null });
  await expect(page.getByText('SIGN IN')).toBeVisible();
  await expect(page.getByText('TRIPS', { exact: true })).toHaveCount(0);
});
