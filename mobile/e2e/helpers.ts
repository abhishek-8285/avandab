import { type Page, type Route } from '@playwright/test';

// Shared fixtures for the driver E2E specs: injected session + API mocking.
// The Go backend is never reached; every /api/v1 request is fulfilled locally.

export const DRIVER_ID = 'drv_e2e_001';
export const AUTH_TOKEN = 'e2e-test-token';
export const AUTH_USER = JSON.stringify({
  id: 'usr_e2e_001',
  name: 'E2E Driver',
  role: 'driver',
  email: 'e2e@avandab.com',
  driverId: DRIVER_ID,
});

/** Seed the session localStorage keys authStore.loadSession() reads on web. */
export async function injectAuth(page: Page): Promise<void> {
  await page.addInitScript(
    ({ token, user }: { token: string; user: string }) => {
      window.localStorage.setItem('auth_token', token);
      window.localStorage.setItem('auth_user', user);
    },
    { token: AUTH_TOKEN, user: AUTH_USER }
  );
}

export interface ApiCall {
  path: string;
  method: string;
  route: Route;
}

/** Return true from the handler when it fulfilled the route itself. */
export type ApiHandler = (call: ApiCall) => Promise<boolean> | boolean;

/**
 * Intercept every /api/v1 request. Unhandled calls get an empty 200 JSON body
 * so background boot traffic (trips, telemetry, mqtt credentials, ...) never
 * hits the real network or the app's error states.
 */
export async function mockApi(page: Page, handler?: ApiHandler): Promise<void> {
  await page.route('**/api/v1/**', async (route) => {
    const url = new URL(route.request().url());
    const call: ApiCall = { path: url.pathname, method: route.request().method(), route };
    if (handler && (await handler(call))) return;
    await route.fulfill({ status: 200, contentType: 'application/json', body: '{}' });
  });
}

/**
 * Keep the browser hermetic: the driver shell opens an MQTT websocket to the
 * real broker, and the leaked sockets make repeated runs in one browser fail
 * with net::ERR_INSUFFICIENT_RESOURCES. Mock every websocket instead.
 */
export async function mockRealtime(page: Page): Promise<void> {
  await page.routeWebSocket(/.*/, () => {});
}

export async function fulfillJson(
  route: Route,
  body: unknown,
  status = 200
): Promise<void> {
  await route.fulfill({
    status,
    contentType: 'application/json',
    body: JSON.stringify(body),
  });
}
