import fs from 'node:fs';
import path from 'node:path';
import { expect, test, type Locator, type Page } from '@playwright/test';
import { fulfillJson, injectAuth, mockApi, mockRealtime } from './helpers';

// ─────────────────────────────────────────────────────────────────────────────
// Button sweep E2E: every button on every reachable screen is pressed once
// against the static web export with the Go backend fully mocked.
//
// Each case starts from a fresh page load (open() below), presses exactly one
// control and asserts either an observable consequence or, when the web
// platform cannot show one, records it in the printed sweep report. A press
// never leaves the app on the ErrorBoundary and never raises an uncaught
// exception (both asserted after every case).
//
// Screens unreachable in this build are listed in UNREACHABLE below instead of
// being faked: the auth stack boots on Login and nothing navigates to them.
// ─────────────────────────────────────────────────────────────────────────────

const DIST_INDEX = path.join(__dirname, '..', 'dist-web', 'index.html');
const DIST = fs.existsSync(DIST_INDEX);
const FIXTURE = path.join(__dirname, 'fixtures', 'sample-doc.png');
const TRIP_ID = 'trip_e2e_001';

const TRIP_ACTIVE = {
  id: TRIP_ID,
  trip_number: 'TRP-E2E-0001',
  driver_name: 'E2E Driver',
  vehicle_plate: 'MH12AB1234',
  origin: 'Pune Warehouse',
  destination: 'Mumbai Hub',
  status: 'pending',
  departure_time: '2026-12-22T09:00:00Z',
};
const TRIP_HISTORY = { ...TRIP_ACTIVE, id: 'trip_e2e_002', trip_number: 'TRP-E2E-0002', status: 'completed' };

const OFFER = {
  id: 'off_e2e_001',
  booking_id: 'bk_e2e_0001',
  driver_id: 'drv_e2e_001',
  vehicle_id: 'veh_e2e_001',
  status: 'offered',
  offered_at: '2026-12-22T09:00:00Z',
  expires_at: '2026-12-22T09:30:00Z',
  origin: 'Pune Warehouse',
  destination: 'Mumbai Hub',
  cargo_type: 'FMCG',
  payout: 12500,
};

const TICKET = {
  ticket: 'TKT-E2E-1001',
  subject: 'Settlement not received',
  category: 'payment',
  message: 'My settlement for trip TRP-E2E-0001 is missing.',
  status: 'pending',
  created_at: '2026-12-22T10:00:00Z',
};

const DRIVER_PROFILE = {
  driver_id: 'drv_e2e_001',
  name: 'E2E Driver',
  phone: '9876543210',
  status: 'active',
  vehicle_plate: 'MH12AB1234',
};

const MANAGER_KPIS = {
  todays_trips_count: 4,
  active_trips_count: 2,
  completed_trips_count: 9,
  cancelled_trips_count: 1,
  available_vehicles_count: 3,
  available_drivers_count: 5,
  pending_payments_count: 2,
  monthly_revenue: 125000,
  attention: {
    unassigned_bookings: 1,
    maintenance_due: 2,
    open_work_orders: 1,
    garage_vehicles: 1,
    open_alerts: 3,
    active_dtcs: 0,
    expiring_ewaybills: 1,
    pending_kharcha: 2,
    low_fastag: 1,
    total: 8,
  },
};

const MANAGER_TRIP = {
  trip_id: 'trip_mgr_1',
  trip_number: 'TRP-MGR-1',
  status: 'in_transit',
  origin: 'Pune',
  destination: 'Nashik',
  driver: { id: 'drv_1', name: 'Ravi' },
  vehicle: { id: 'veh_1', registration_number: 'MH12XY0001' },
  telemetry: { speed: 48, remaining_km: 120 },
  progression: { total_stops: 3, completed_stops: 1, progress_percent: 33, all_stops_completed: false },
  safety: { has_active_sos: false, active_alerts_count: 0, is_deviated: false },
};

const MANAGER_VEHICLE = {
  id: 'veh_1',
  registration_number: 'MH12XY0001',
  vehicle_type: 'Truck',
  status: 'available',
  fuel_type: 'diesel',
  current_mileage: 45210,
};

const PENDING_EXPENSE = {
  id: 'exp_e2e_1',
  trip_id: TRIP_ID,
  driver_id: 'drv_e2e_001',
  driver_name: 'E2E Driver',
  expense_type: 'fuel',
  amount: 1250,
  description: 'Diesel at HPCL',
  status: 'pending',
  created_at: '2026-12-22T10:00:00Z',
};

// Screens the user asked to sweep that this build cannot reach from the UI.
const UNREACHABLE: Record<string, string> = {
  GetStarted:
    'AuthStack initialRouteName is Login (App.tsx:99) and no reachable control navigates to GetStarted',
  OnboardingOverview: 'only reachable from GetStarted, which is unreachable',
  BookingSchedule: 'only reachable from OnboardingOverview, which is unreachable',
  QRDemo:
    'only entry is the GetStarted QR button, rendered as {false && __DEV__} (GetStartedScreen.tsx:149)',
};

// ── shared mock backend ──────────────────────────────────────────────────────

interface BackendOpts {
  trips?: 'none' | 'active' | 'history';
  offer?: boolean;
  ticket?: boolean;
  pendingExpense?: boolean;
  payoutAccount?: 'none' | 'unverified';
  forgotResetLink?: boolean;
}

async function installBackend(page: Page, opts: BackendOpts = {}) {
  const log = {
    commands: [] as any[],
    expenses: [] as string[],
    pod: [] as string[],
    approve: [] as string[],
    reject: [] as string[],
    advances: [] as any[],
    verify: 0,
    supportPosts: [] as any[],
    forgot: [] as any[],
  };
  let tickets: any[] = opts.ticket ? [TICKET] : [];
  let payoutStatus: string | null = opts.payoutAccount === 'unverified' ? 'unverified' : null;

  const tripList = () =>
    opts.trips === 'history' ? [TRIP_HISTORY] : opts.trips === 'active' ? [TRIP_ACTIVE] : [];

  const install = mockApi(page, async ({ path, method, route }) => {
    if (path === '/api/v1/trips' && method === 'GET') {
      await fulfillJson(route, { trips: tripList(), total: tripList().length });
      return true;
    }
    if (path === '/api/v1/drivers/me' && method === 'GET') {
      await fulfillJson(route, DRIVER_PROFILE);
      return true;
    }
    if (path === '/api/v1/drivers/me/offers' && method === 'GET') {
      await fulfillJson(route, opts.offer ? [OFFER] : []);
      return true;
    }
    if (path === '/api/v1/drivers/me/commands' && method === 'POST') {
      log.commands.push(route.request().postDataJSON());
      await fulfillJson(route, { success: true });
      return true;
    }
    if (path === '/api/v1/drivers/me/support/tickets' && method === 'GET') {
      await fulfillJson(route, { tickets });
      return true;
    }
    if (path === '/api/v1/drivers/me/support/tickets' && method === 'POST') {
      log.supportPosts.push(route.request().postDataJSON());
      tickets = [TICKET];
      await fulfillJson(route, { ticket: TICKET.ticket }, 201);
      return true;
    }
    if (path === '/api/v1/drivers/me/issues' && method === 'GET') {
      await fulfillJson(route, { issues: [] });
      return true;
    }
    if (path === '/api/v1/drivers/me/issues' && method === 'POST') {
      await fulfillJson(route, { ok: true });
      return true;
    }
    if (path === '/api/v1/drivers/me/payouts' && method === 'GET') {
      await fulfillJson(route, {
        rail_enabled: true,
        account: payoutStatus
          ? { masked: '••••1234', bank_name: 'HDFC Bank', ifsc: 'HDFC0001234', verification_status: payoutStatus }
          : null,
        payouts: [],
      });
      return true;
    }
    if (path === '/api/v1/drivers/me/payout-account/verify' && method === 'POST') {
      log.verify += 1;
      payoutStatus = 'verified';
      await fulfillJson(route, { status: 'verified' });
      return true;
    }
    if (path === '/api/v1/kharcha/expense' && method === 'POST') {
      log.expenses.push(route.request().postData() ?? '');
      await fulfillJson(route, { id: 'exp_e2e_1' });
      return true;
    }
    if (path === `/api/v1/trips/${TRIP_ID}/deliver-pod` && method === 'POST') {
      log.pod.push(route.request().postData() ?? '');
      await fulfillJson(route, { trip_number: TRIP_ACTIVE.trip_number });
      return true;
    }
    if (path === '/api/v1/manager/dashboard') {
      await fulfillJson(route, MANAGER_KPIS);
      return true;
    }
    if (path === '/api/v1/control-tower/trips') {
      await fulfillJson(route, [MANAGER_TRIP]);
      return true;
    }
    if (path === '/api/v1/vehicles') {
      await fulfillJson(route, [MANAGER_VEHICLE]);
      return true;
    }
    if (path === '/api/v1/kharcha/pending' && method === 'GET') {
      // Always serve the claim so each isolated case starts with a card; the
      // screen removes it from local state after approve/reject.
      await fulfillJson(route, opts.pendingExpense ? [PENDING_EXPENSE] : []);
      return true;
    }
    if (/\/api\/v1\/kharcha\/[^/]+\/approve$/.test(path) && method === 'POST') {
      log.approve.push(path);
      await fulfillJson(route, { status: 'approved', expense_id: PENDING_EXPENSE.id });
      return true;
    }
    if (/\/api\/v1\/kharcha\/[^/]+\/reject$/.test(path) && method === 'POST') {
      log.reject.push(route.request().postData() ?? '');
      await fulfillJson(route, { status: 'rejected', expense_id: PENDING_EXPENSE.id });
      return true;
    }
    if (path === '/api/v1/auth/forgot-password' && method === 'POST') {
      log.forgot.push(route.request().postDataJSON());
      await fulfillJson(route, opts.forgotResetLink ? { reset_link: 'https://avandab.com/reset?token=e2e' } : { ok: true });
      return true;
    }
    return false;
  });

  // Paisa (driver wallet) and receipt-OCR endpoints live outside /api/v1.
  const auxHandler = async (route: import('@playwright/test').Route) => {
    const path = new URL(route.request().url()).pathname;
    const method = route.request().method();
    if (path === '/api/driver/balance') {
      await fulfillJson(route, { running_balance: 5000, pending_advances: 0 });
      return;
    }
    if (path === '/api/driver/settlements') {
      await fulfillJson(route, { settlements: [] });
      return;
    }
    if (path === '/api/driver/advances' && method === 'GET') {
      await fulfillJson(route, { advances: [] });
      return;
    }
    if (path === '/api/driver/advances' && method === 'POST') {
      log.advances.push(route.request().postDataJSON());
      await fulfillJson(route, { id: 'adv_e2e', status: 'pending' }, 201);
      return;
    }
    await fulfillJson(route, {});
  };
  await page.route('**/api/driver/**', auxHandler);
  await page.route('**/api/expenses/**', auxHandler);

  return { log, install };
}

// ── sweep plumbing ──────────────────────────────────────────────────────────

const pressed: Record<string, string[]> = {};
const skipped: Record<string, string[]> = {};
const notes: Record<string, string[]> = {};

function record(screen: string, kind: 'pressed' | 'skipped' | 'note', value: string) {
  const bucket = kind === 'pressed' ? pressed : kind === 'skipped' ? skipped : notes;
  (bucket[screen] ??= []).push(value);
}

function reportScreen(screen: string) {
  const p = pressed[screen] ?? [];
  const s = skipped[screen] ?? [];
  const n = notes[screen] ?? [];
  console.log(
    `[SWEEP] ${screen}: pressed ${p.length}${p.length ? ` (${p.join(', ')})` : ''}` +
      `${s.length ? ` | skipped ${s.length}: ${s.join(' | ')}` : ''}` +
      `${n.length ? ` | notes: ${n.join(' | ')}` : ''}`
  );
}

interface SweepCase {
  id: string;
  open?: (page: Page) => Promise<void>;
  act: (page: Page) => Promise<void>;
  skip?: string;
}

async function sweep(page: Page, screen: string, open: (p: Page) => Promise<void>, cases: SweepCase[], pageErrors: string[]) {
  if (UNREACHABLE[screen]) {
    record(screen, 'skipped', `screen unreachable: ${UNREACHABLE[screen]}`);
    reportScreen(screen);
    return;
  }
  for (const c of cases) {
    if (c.skip) {
      record(screen, 'skipped', `${c.id} (${c.skip})`);
      continue;
    }
    await (c.open ?? open)(page);
    await c.act(page);
    await expect(page.getByTestId('error-boundary-screen'), `error boundary after ${screen}/${c.id}`).toHaveCount(0);
    expect([...pageErrors], `uncaught exceptions after ${screen}/${c.id}`).toEqual([]);
    record(screen, 'pressed', c.id);
  }
  reportScreen(screen);
}

const visText = (page: Page, text: string) => page.getByText(text, { exact: true }).filter({ visible: true }).first();
const visBtn = (page: Page, name: string | RegExp) => page.getByRole('button', { name }).filter({ visible: true }).first();
const visTab = (page: Page, name: string) => page.getByRole('tab', { name }).filter({ visible: true }).first();
const visRadio = (page: Page, name: string) => page.getByRole('radio', { name }).filter({ visible: true }).first();
const visLabel = (page: Page, name: string) => page.getByLabel(name).filter({ visible: true }).first();

async function chooseFile(page: Page, trigger: Locator) {
  const [chooser] = await Promise.all([page.waitForEvent('filechooser'), trigger.click()]);
  await chooser.setFiles(FIXTURE);
}

// The voice sheet is taller than the 430x932 viewport and has no scroll
// container, so lower controls can be off-screen. Try a real click first;
// fall back to dispatching the DOM click so the handler is still exercised.
async function clickOrDispatch(loc: Locator, screen: string, id: string) {
  try {
    await loc.click({ timeout: 2000 });
  } catch {
    await loc.dispatchEvent('click');
    record(screen, 'note', `${id}: rendered outside the viewport (sheet has no scroll), pressed via dispatched click`);
  }
}

// ── app boots ───────────────────────────────────────────────────────────────

function requireDist() {
  test.skip(!DIST, 'no web export at dist-web/index.html - run `npm run build:web`');
}

async function bootDriver(page: Page) {
  await page.goto('/');
  await expect(page.getByText('TRIPS', { exact: true }).filter({ visible: true }).first()).toBeVisible({ timeout: 15000 });
}

async function bootAuth(page: Page) {
  await page.goto('/');
  await expect(page.getByText('SIGN IN').filter({ visible: true }).first()).toBeVisible({ timeout: 15000 });
}

async function injectManagerAuth(page: Page) {
  await page.addInitScript(
    ({ token, user }: { token: string; user: string }) => {
      window.localStorage.setItem('auth_token', token);
      window.localStorage.setItem('auth_user', user);
    },
    {
      token: 'e2e-test-token',
      user: JSON.stringify({
        id: 'usr_e2e_mgr',
        name: 'E2E Manager',
        role: 'admin',
        email: 'manager@avandab.com',
      }),
    }
  );
}

async function bootManager(page: Page) {
  await page.goto('/');
  await expect(page.getByText('MANAGER COCKPIT')).toBeVisible({ timeout: 15000 });
}

async function openProfile(page: Page) {
  await bootDriver(page);
  await visLabel(page, 'Settings & Profile').click();
  await expect(page.getByRole('button', { name: 'Document Vault' })).toBeVisible();
}

async function openVault(page: Page) {
  await openProfile(page);
  await visBtn(page, 'Document Vault').click();
  await expect(page.getByText('Driving Licence (Front)')).toBeVisible();
}

async function openSupport(page: Page) {
  await openProfile(page);
  await visBtn(page, 'Help & Support').click();
  await expect(page.getByText('NEW REQUEST', { exact: true })).toBeVisible();
}

async function openKhata(page: Page) {
  await bootDriver(page);
  // The trip query must land before ADD EXPENSE, otherwise activeTrip is still
  // null and the button only fires a no-op Alert.
  await expect(page.getByText('TRP-E2E-0001').filter({ visible: true }).first()).toBeVisible();
  await visText(page, 'KHATA').click();
  await expect(page.getByText('DRIVER WALLET')).toBeVisible();
}

async function openExpense(page: Page) {
  await openKhata(page);
  await visText(page, 'ADD EXPENSE').click();
  await expect(page.getByText('LOG EXPENSE', { exact: true })).toBeVisible();
}

async function openVoice(page: Page) {
  await bootDriver(page);
  await visLabel(page, 'Voice Kharcha').click();
  await expect(page.getByText('VOICE KHARCHA (आवाज़ से खर्चा)')).toBeVisible();
}

async function openEPod(page: Page) {
  await bootDriver(page);
  await visLabel(page, 'Quick Camera & Scan').click();
  await visText(page, 'Proof of Delivery (e-POD)').click();
  await expect(page.getByText('PROOF OF DELIVERY (e-POD)', { exact: true })).toBeVisible();
}

async function openActiveNav(page: Page) {
  await bootDriver(page);
  await visBtn(page, 'Start map navigation').click();
  await expect(page.getByRole('button', { name: 'Go back' }).filter({ visible: true }).first()).toBeVisible();
}

// ── tests ──────────────────────────────────────────────────────────────────

test.describe.configure({ timeout: 240_000 });

test.describe('button sweep', () => {
  let pageErrors: string[];
  test.beforeEach(async ({ page }) => {
    pageErrors = [];
    page.on('pageerror', (e) => pageErrors.push(e.message));
  });

  test('auth screens: Login, Register, ForgotPassword', async ({ page }) => {
    requireDist();
    await installBackend(page, { forgotResetLink: true });

    await sweep(page, 'Login', bootAuth, [
      {
        id: 'Forgot password',
        act: async (p) => {
          await visBtn(p, 'Forgot password').click();
          await expect(p.getByText('RESET PASSWORD', { exact: true })).toBeVisible();
        },
      },
      {
        id: 'Show password',
        act: async (p) => {
          await visBtn(p, 'Show password').click();
          await expect(visBtn(p, 'Hide password')).toBeVisible();
        },
      },
      {
        id: 'Enter duty (empty form)',
        act: async (p) => {
          await visBtn(p, 'Enter duty').click();
          await expect(p.getByText('Please enter both email and password.')).toBeVisible();
        },
      },
      {
        id: 'Register link',
        act: async (p) => {
          await visBtn(p, 'Register for a driver account').click();
          await expect(p.getByText('DRIVER REGISTRATION', { exact: true })).toBeVisible();
        },
      },
    ], pageErrors);

    const openRegister = async (p: Page) => {
      await bootAuth(p);
      await visBtn(p, 'Register for a driver account').click();
      await expect(p.getByText('DRIVER REGISTRATION', { exact: true })).toBeVisible();
    };

    await sweep(page, 'Register', openRegister, [
      {
        id: 'Back to sign in (header)',
        act: async (p) => {
          await p.getByRole('button', { name: 'Back to sign in' }).filter({ visible: true }).first().click();
          await expect(p.getByText('SIGN IN').filter({ visible: true }).first()).toBeVisible();
        },
      },
      {
        id: 'Cancel registration',
        act: async (p) => {
          await visBtn(p, 'Cancel registration').click();
          await expect(p.getByText('SIGN IN').filter({ visible: true }).first()).toBeVisible();
        },
      },
      {
        id: 'Submit registration (empty form)',
        act: async (p) => {
          await visBtn(p, 'Submit registration').click();
          await expect(p.getByText('Please fill in your name, email and password.')).toBeVisible();
        },
      },
      {
        id: 'Back to sign in (bottom link)',
        act: async (p) => {
          await p.getByRole('button', { name: 'Back to sign in' }).filter({ visible: true }).nth(1).click();
          await expect(p.getByText('SIGN IN').filter({ visible: true }).first()).toBeVisible();
        },
      },
    ], pageErrors);

    const openForgot = async (p: Page) => {
      await bootAuth(p);
      await visBtn(p, 'Forgot password').click();
      await expect(p.getByText('RESET PASSWORD', { exact: true })).toBeVisible();
    };

    await sweep(page, 'ForgotPassword', openForgot, [
      {
        id: 'Back to sign in (header)',
        act: async (p) => {
          await p.getByRole('button', { name: 'Back to sign in' }).filter({ visible: true }).first().click();
          await expect(p.getByText('SIGN IN').filter({ visible: true }).first()).toBeVisible();
        },
      },
      {
        id: 'Send reset link (empty email)',
        act: async (p) => {
          await visBtn(p, 'Send reset link').click();
          await expect(p.getByText('Please enter your registered email address.')).toBeVisible();
        },
      },
      {
        id: 'Send reset link (filled email)',
        act: async (p) => {
          await visLabel(p, 'Registered email').fill('driver@example.com');
          await visBtn(p, 'Send reset link').click();
          await expect(p.getByText('REQUEST SUBMITTED')).toBeVisible();
        },
      },
      {
        id: 'Return to sign in (success state)',
        open: async (p) => {
          await openForgot(p);
          await visLabel(p, 'Registered email').fill('driver@example.com');
          await visBtn(p, 'Send reset link').click();
          await expect(p.getByText('REQUEST SUBMITTED')).toBeVisible();
        },
        act: async (p) => {
          await visBtn(p, 'Return to sign in').click();
          await expect(p.getByText('SIGN IN').filter({ visible: true }).first()).toBeVisible();
        },
      },
      {
        id: 'Open reset link (dev)',
        skip: 'opens an external URL in a new tab - system action, cannot be asserted in-app',
      },
    ], pageErrors);

    // Recorded, not faked: these routes exist but nothing in the UI reaches them.
    for (const screen of Object.keys(UNREACHABLE)) {
      record(screen, 'skipped', UNREACHABLE[screen]);
      reportScreen(screen);
    }
  });

  test('driver main: trips tab (header, banner, filters, trip card, quick scan)', async ({ page }) => {
    requireDist();

    await installBackend(page, { trips: 'active' });
    await mockRealtime(page);
    await injectAuth(page);

    await sweep(page, 'Main / Trips', bootDriver, [
      {
        id: 'Quick Camera & Scan (opens sheet)',
        act: async (p) => {
          await visLabel(p, 'Quick Camera & Scan').click();
          await expect(p.getByText('Quick Camera & Scan').filter({ visible: true }).last()).toBeVisible();
        },
      },
      {
        id: 'Quick scan: Log Fuel / Expense Receipt',
        open: async (p) => {
          await bootDriver(p);
          await visLabel(p, 'Quick Camera & Scan').click();
        },
        act: async (p) => {
          await visText(p, 'Log Fuel / Expense Receipt').click();
          await expect(p.getByText('EXPENSE', { exact: true })).toBeVisible();
        },
      },
      {
        id: 'Quick scan: close icon',
        skip: 'icon-only TouchableOpacity with no accessibility label, role or testID - no selectable handle',
      },
      {
        id: 'Settings & Profile (header)',
        act: async (p) => {
          await visLabel(p, 'Settings & Profile').click();
          await expect(p.getByRole('button', { name: 'Document Vault' })).toBeVisible();
        },
      },
      {
        id: 'Driver identity row',
        act: async (p) => {
          await visText(p, 'E2E Driver · #E2E001').click();
          await expect(p.getByRole('button', { name: 'Document Vault' })).toBeVisible();
        },
      },
      {
        id: 'TRIPS tab',
        act: async (p) => {
          await visText(p, 'TRIPS').click();
          await expect(visText(p, 'Active Trips')).toBeVisible();
        },
      },
      {
        id: 'DISPATCH tab',
        act: async (p) => {
          await visText(p, 'DISPATCH').click();
          await expect(p.getByText('DISPATCH LOADS')).toBeVisible();
        },
      },
      {
        id: 'KHATA tab',
        act: async (p) => {
          await visText(p, 'KHATA').click();
          await expect(p.getByText('DRIVER WALLET')).toBeVisible();
        },
      },
      {
        id: 'Active Trips filter',
        act: async (p) => {
          await visText(p, 'Active Trips').click();
          await expect(p.getByText('TRP-E2E-0001').filter({ visible: true }).first()).toBeVisible();
        },
      },
      {
        id: 'Trip History filter',
        act: async (p) => {
          await visText(p, 'Trip History').click();
          await expect(p.getByText('Completed and cancelled trips will appear here.')).toBeVisible();
        },
      },
      {
        id: 'Documents incomplete banner (SETUP)',
        act: async (p) => {
          await visText(p, 'SETUP').click();
          await expect(p.getByText('Driver Onboarding', { exact: true })).toBeVisible();
        },
      },
      {
        id: 'Trip card: Play Voice Alert & Push Notification',
        act: async (p) => {
          await visBtn(p, 'Play Voice Alert & Push Notification').click();
          // NotificationService is a best-effort side channel on web: nothing
          // in the DOM changes, the press only must not crash.
          record('Main / Trips', 'note', 'Play Voice Alert pressed: no assertable DOM effect on web');
        },
      },
      {
        id: 'Trip card: Start map navigation',
        act: async (p) => {
          await visBtn(p, 'Start map navigation').click();
          await expect(p.getByRole('button', { name: 'Go back' }).filter({ visible: true }).first()).toBeVisible();
        },
      },
      {
        id: 'Voice Kharcha FAB',
        act: async (p) => {
          await visLabel(p, 'Voice Kharcha').click();
          await expect(p.getByText('VOICE KHARCHA (आवाज़ से खर्चा)')).toBeVisible();
        },
      },
    ], pageErrors);
  });

  test('driver main: dispatch offers and khata wallet', async ({ page }) => {
    requireDist();

    const { log } = await installBackend(page, { trips: 'active', offer: true, payoutAccount: 'unverified' });
    await mockRealtime(page);
    await injectAuth(page);

    const openDispatch = async (p: Page) => {
      await bootDriver(p);
      await visText(p, 'DISPATCH').click();
      await expect(p.getByText('NEW DISPATCH OFFER')).toBeVisible();
    };

    await sweep(page, 'Main / Dispatch', openDispatch, [
      {
        id: 'Decline offer',
        act: async (p) => {
          await visText(p, 'Decline').click();
          await expect.poll(() => log.commands.filter((c) => c.type === 'REJECT_OFFER').length).toBe(1);
        },
      },
      {
        id: 'Accept Dispatch',
        act: async (p) => {
          await visText(p, 'Accept Dispatch').click();
          await expect.poll(() => log.commands.filter((c) => c.type === 'ACCEPT_OFFER').length).toBe(1);
        },
      },
    ], pageErrors);

    await sweep(page, 'Main / Khata', openKhata, [
      {
        id: 'REQUEST ADVANCE (opens form)',
        act: async (p) => {
          await visText(p, 'REQUEST ADVANCE').click();
          await expect(visText(p, 'SUBMIT REQUEST')).toBeVisible();
        },
      },
      {
        id: 'ADD EXPENSE',
        act: async (p) => {
          await visText(p, 'ADD EXPENSE').click();
          await expect(p.getByText('LOG EXPENSE', { exact: true })).toBeVisible();
        },
      },
      {
        id: 'Quick amount chips (+₹500 / +₹1000 / +₹2000 / +₹5000)',
        open: async (p) => {
          await openKhata(p);
          await visText(p, 'REQUEST ADVANCE').click();
        },
        act: async (p) => {
          const amount = visLabel(p, 'Amount');
          for (const chip of ['+₹500', '+₹1000', '+₹2000', '+₹5000']) {
            await visText(p, chip).click();
            await expect(amount).toHaveValue(chip.slice(2));
          }
        },
      },
      {
        id: 'SUBMIT REQUEST',
        open: async (p) => {
          await openKhata(p);
          await visText(p, 'REQUEST ADVANCE').click();
        },
        act: async (p) => {
          await visText(p, '+₹500').click();
          await visText(p, 'SUBMIT REQUEST').click();
          await expect.poll(() => log.advances.length).toBe(1);
          expect(log.advances[0]).toMatchObject({ amount: 500 });
        },
      },
      {
        id: 'START PENNY-DROP VERIFICATION',
        act: async (p) => {
          await visBtn(p, 'START PENNY-DROP VERIFICATION').click();
          await expect.poll(() => log.verify).toBe(1);
          await expect(visBtn(p, 'START PENNY-DROP VERIFICATION')).toHaveCount(0);
        },
      },
    ], pageErrors);
  });

  test('profile: modals, language, voice toggle', async ({ page }) => {
    requireDist();
    await installBackend(page);
    await mockRealtime(page);
    await injectAuth(page);

    await sweep(page, 'Profile', openProfile, [
      {
        id: 'Go back',
        act: async (p) => {
          await visBtn(p, 'Go back').click();
          await expect(page.getByText('TRIPS', { exact: true }).filter({ visible: true }).first()).toBeVisible();
        },
      },
      {
        id: 'ON DUTY pill (opens duty modal)',
        act: async (p) => {
          await visBtn(p, 'ON DUTY').click();
          await expect(p.getByText('Update Duty Status')).toBeVisible();
        },
      },
      {
        id: 'Duty modal: ON BREAK',
        open: async (p) => {
          await openProfile(p);
          await visBtn(p, 'ON DUTY').click();
        },
        act: async (p) => {
          await visText(p, 'ON BREAK').last().click();
          await expect(visBtn(p, 'ON BREAK')).toBeVisible();
        },
      },
      {
        id: 'Duty modal: OFF DUTY',
        open: async (p) => {
          await openProfile(p);
          await visBtn(p, 'ON DUTY').click();
        },
        act: async (p) => {
          await visText(p, 'OFF DUTY').last().click();
          await expect(visBtn(p, 'OFF DUTY')).toBeVisible();
        },
      },
      {
        id: 'Duty modal: close icon',
        skip: 'icon-only TouchableOpacity with no accessibility label, role or testID - no selectable handle',
      },
      {
        id: 'Mobile Phone row (opens modal)',
        act: async (p) => {
          await visBtn(p, 'Mobile Phone').click();
          await expect(p.getByText('New 10-digit Phone Number:')).toBeVisible();
        },
      },
      {
        id: 'Phone modal: Request via Support (valid number)',
        open: async (p) => {
          await openProfile(p);
          await visBtn(p, 'Mobile Phone').click();
        },
        act: async (p) => {
          await p.locator('input').filter({ visible: true }).nth(0).fill('9876543211');
          await visText(p, 'Request via Support').click();
          await expect(p.getByText('NEW REQUEST', { exact: true })).toBeVisible();
        },
      },
      {
        id: 'Phone modal: close icon',
        skip: 'icon-only TouchableOpacity with no accessibility label, role or testID - no selectable handle',
      },
      {
        id: 'Document Vault row',
        act: async (p) => {
          await visBtn(p, 'Document Vault').click();
          await expect(p.getByText('Driving Licence (Front)')).toBeVisible();
        },
      },
      {
        id: 'Help & Support row',
        act: async (p) => {
          await visBtn(p, 'Help & Support').click();
          await expect(p.getByText('NEW REQUEST', { exact: true })).toBeVisible();
        },
      },
      {
        id: 'App Language row (opens modal)',
        act: async (p) => {
          await visBtn(p, 'App Language').click();
          await expect(p.getByText('भाषा चुनें / Select Language')).toBeVisible();
        },
      },
      {
        id: 'Language modal: हिन्दी option',
        open: async (p) => {
          await openProfile(p);
          await visBtn(p, 'App Language').click();
        },
        act: async (p) => {
          await visText(p, 'हिन्दी').first().click();
          await expect(p.getByText('भाषा चुनें / Select Language')).toHaveCount(0);
        },
      },
      {
        id: 'Vernacular Voice Announcements toggle',
        act: async (p) => {
          await p.getByText('Vernacular Voice Announcements').click();
          await expect(p.getByText('MUTED')).toBeVisible();
        },
      },
      {
        id: 'SIGN OUT OF DEVICE',
        skip: 'destructive: ends the session; the confirm dialog is a no-op on web so the flow cannot be completed safely here',
      },
    ], pageErrors);
  });

  test('document vault: every card camera + upload', async ({ page }) => {
    requireDist();
    await installBackend(page);
    await mockRealtime(page);
    await injectAuth(page);

    await sweep(page, 'Document Vault', openVault, [
      {
        id: 'Back',
        act: async (p) => {
          await visBtn(p, 'Back').click();
          await expect(p.getByRole('button', { name: 'Document Vault' })).toBeVisible();
        },
      },
      {
        id: '11 × Camera Scan + 11 × Upload File',
        act: async (p) => {
          for (let i = 0; i < 11; i++) {
            for (const action of ['Camera Scan', 'Upload File']) {
              const trigger = p.getByRole('button', { name: action }).filter({ visible: true }).nth(i);
              await chooseFile(p, trigger);
              // capture -> compress -> hash -> queue -> POST -> COMPLETE; the
              // button is only re-enabled once the card leaves the busy state.
              await expect(p.getByRole('button', { name: action }).filter({ visible: true }).nth(i)).toBeEnabled();
            }
          }
          await expect(p.getByText('UPLOADED', { exact: true })).toHaveCount(11);
          record('Document Vault', 'note', 'all 22 capture actions driven via filechooser; every card reached UPLOADED');
        },
      },
    ], pageErrors);
  });

  test('support: categories, validation, create ticket', async ({ page }) => {
    requireDist();
    await installBackend(page);
    await mockRealtime(page);
    await injectAuth(page);

    await sweep(page, 'Support', openSupport, [
      {
        id: 'Back',
        act: async (p) => {
          await visBtn(p, 'Back').click();
          await expect(p.getByRole('button', { name: 'Document Vault' })).toBeVisible();
        },
      },
      ...[
        'General',
        'Payment',
        'Trip',
        'Documents',
        'App issue',
      ].map((category) => ({
        id: `Category chip: ${category}`,
        act: async (p: Page) => {
          await visRadio(p, category).click();
          record('Support', 'note', `${category} chip: selection is style-only, not exposed to the DOM`);
        },
      })),
      {
        id: 'Submit request (empty form)',
        act: async (p) => {
          await visBtn(p, 'Submit request').click();
          // Alert.alert is a no-op on web (react-native-web Alert.alert(){}),
          // so the only honest assertion is that the form is still intact.
          await expect(p.getByText('NEW REQUEST', { exact: true })).toBeVisible();
          record('Support', 'note', 'empty submit: validation Alert is a no-op on web');
        },
      },
      {
        id: 'Submit request (filled form)',
        act: async (p) => {
          await visLabel(p, 'SUBJECT').fill('Settlement not received');
          await visRadio(p, 'Payment').click();
          await visLabel(p, 'MESSAGE').fill('My settlement for trip TRP-E2E-0001 is missing.');
          await visBtn(p, 'Submit request').click();
          await expect(p.getByText(TICKET.subject)).toBeVisible();
          await expect(p.getByText(/TKT-E2E-1001 ·/)).toBeVisible();
        },
      },
    ], pageErrors);
  });

  test('expense: type chips, receipt pickers, submit', async ({ page }) => {
    requireDist();
    const { log } = await installBackend(page, { trips: 'active' });
    await mockRealtime(page);
    await injectAuth(page);

    await sweep(page, 'Expense', openExpense, [
      {
        id: 'Go back',
        act: async (p) => {
          await visBtn(p, 'Go back').click();
          await expect(p.getByText('DRIVER WALLET')).toBeVisible();
        },
      },
      ...['FUEL', 'TOLL', 'RTO', 'TYRE', 'BHATTA'].map((type) => ({
        id: `Expense type: ${type}`,
        act: async (p: Page) => {
          await visRadio(p, `Expense type ${type}`).click();
          record('Expense', 'note', `${type} chip: selection is style-only, not exposed to the DOM`);
        },
      })),
      {
        id: 'CAMERA (receipt photo)',
        act: async (p) => {
          await chooseFile(p, visBtn(p, 'Take receipt photo with camera'));
          await expect(visText(p, 'CHANGE')).toBeVisible();
        },
      },
      {
        id: 'GALLERY (receipt photo)',
        act: async (p) => {
          await chooseFile(p, visBtn(p, 'Pick receipt photo from gallery'));
          await expect(visText(p, 'CHANGE')).toBeVisible();
        },
      },
      {
        id: 'CHANGE receipt photo',
        open: async (p) => {
          await openExpense(p);
          await chooseFile(p, visBtn(p, 'Take receipt photo with camera'));
        },
        act: async (p) => {
          await chooseFile(p, visBtn(p, 'Change receipt photo'));
          await expect(visText(p, 'CHANGE')).toBeVisible();
        },
      },
      {
        id: 'REMOVE receipt photo',
        open: async (p) => {
          await openExpense(p);
          await chooseFile(p, visBtn(p, 'Take receipt photo with camera'));
        },
        act: async (p) => {
          await visBtn(p, 'Remove receipt photo').click();
          // Alert confirm is a no-op on web: the receipt intentionally stays.
          await expect(visText(p, 'CHANGE')).toBeVisible();
          record('Expense', 'note', 'remove confirm Alert is a no-op on web, receipt stays attached');
        },
      },
      {
        id: 'Submit expense (disabled while amount empty)',
        act: async (p) => {
          await expect(visBtn(p, 'Submit expense')).toHaveAttribute('aria-disabled', 'true');
        },
      },
      {
        id: 'Submit expense (amount filled)',
        act: async (p) => {
          await visLabel(p, 'Amount in rupees').fill('1250');
          await visLabel(p, 'Expense notes').fill('Diesel at HPCL');
          await visBtn(p, 'Submit expense').click();
          await expect.poll(() => log.expenses.length).toBe(1);
          expect(log.expenses[0]).toContain('trip_id');
          expect(log.expenses[0]).toContain('1250');
        },
      },
    ], pageErrors);
  });

  test('voice kharcha sheet: presets, amount adjusters, save', async ({ page }) => {
    requireDist();
    await installBackend(page, { trips: 'active' });
    await mockRealtime(page);
    await injectAuth(page);

    await sweep(page, 'Voice Kharcha', openVoice, [
      {
        id: 'Close sheet',
        act: async (p) => {
          await visBtn(p, 'Close voice expense sheet').click();
          await expect(p.getByText('VOICE KHARCHA (आवाज़ से खर्चा)')).toHaveCount(0);
        },
      },
      {
        id: 'Mic: start listening',
        act: async (p) => {
          await visBtn(p, 'Start listening — record expense by voice').click();
          // Headless Chrome has no usable microphone/web-speech: either a
          // warning renders or the button flips to Stop listening. Both are
          // accepted; a silent no-op is recorded rather than faked.
          const changed = await expect
            .poll(async () => {
              const warning = await p.getByText(/Voice input is not available|No voice detected|Microphone/).count();
              const listening = await p.getByRole('button', { name: 'Stop listening' }).count();
              return warning + listening;
            }, { timeout: 5000 })
            .toBeGreaterThan(0)
            .then(() => true)
            .catch(() => false);
          if (!changed) record('Voice Kharcha', 'note', 'mic press: no observable state in headless Chrome (permission denied, Alert is a web no-op)');
        },
      },
      ...['HPCL Diesel ₹2500', 'NHAI Toll ₹350', 'Dhaba Food ₹220', 'Tyre Repair ₹150'].map((preset) => ({
        id: `Preset: ${preset}`,
        act: async (p: Page) => {
          await visBtn(p, preset).click();
          await expect(p.getByText('RECORDED AUDIO & EXTRACTED DATA')).toBeVisible();
        },
      })),
      {
        id: 'Decrease amount by 100',
        open: async (p) => {
          await openVoice(p);
          await visBtn(p, 'HPCL Diesel ₹2500').click();
        },
        act: async (p) => {
          await clickOrDispatch(visBtn(p, 'Decrease amount by 100 rupees'), 'Voice Kharcha', 'Decrease amount by 100');
          await expect(visLabel(p, 'Expense amount in rupees')).toHaveValue('2400');
        },
      },
      {
        id: 'Increase amount by 100',
        open: async (p) => {
          await openVoice(p);
          await visBtn(p, 'HPCL Diesel ₹2500').click();
        },
        act: async (p) => {
          await clickOrDispatch(visBtn(p, 'Increase amount by 100 rupees'), 'Voice Kharcha', 'Increase amount by 100');
          await expect(visLabel(p, 'Expense amount in rupees')).toHaveValue('2600');
        },
      },
      {
        id: 'Increase amount by 500',
        open: async (p) => {
          await openVoice(p);
          await visBtn(p, 'HPCL Diesel ₹2500').click();
        },
        act: async (p) => {
          await clickOrDispatch(visBtn(p, 'Increase amount by 500 rupees'), 'Voice Kharcha', 'Increase amount by 500');
          await expect(visLabel(p, 'Expense amount in rupees')).toHaveValue('3000');
        },
      },
      {
        id: 'Confirm & attach voice to passbook',
        open: async (p) => {
          await openVoice(p);
          await visBtn(p, 'HPCL Diesel ₹2500').click();
        },
        act: async (p) => {
          await clickOrDispatch(visBtn(p, 'Confirm and attach voice to passbook'), 'Voice Kharcha', 'Confirm & attach');
          await expect(p.getByText('VOICE KHARCHA (आवाज़ से खर्चा)')).toHaveCount(0);
        },
      },
    ], pageErrors);
  });

  test('e-POD: method tabs, chips, exception drawer, confirm delivery', async ({ page }) => {
    requireDist();
    const { log } = await installBackend(page, { trips: 'active' });
    await mockRealtime(page);
    await injectAuth(page);

    await sweep(page, 'e-POD', openEPod, [
      {
        id: 'Go back',
        act: async (p) => {
          await visBtn(p, 'Go back').click();
          await expect(p.getByText('TRIPS', { exact: true }).filter({ visible: true }).first()).toBeVisible();
        },
      },
      {
        id: 'Tab: Photo Bilty',
        act: async (p) => {
          await visRadio(p, 'Photo Bilty').click();
          await expect(p.getByText('SNAP STAMPED BILTY / GATE PASS')).toBeVisible();
        },
      },
      {
        id: 'Tab: 4-Digit OTP',
        act: async (p) => {
          await visRadio(p, '4-Digit OTP').click();
          await expect(visLabel(p, 'Delivery OTP')).toBeVisible();
        },
      },
      {
        id: 'Tab: Screen Sign',
        act: async (p) => {
          await visRadio(p, 'Screen Sign').click();
          await expect(p.getByText('TAP TO GET RECEIVER SIGNATURE')).toBeVisible();
        },
      },
      {
        id: 'Snap stamped bilty photo',
        skip: 'opens the device camera - system action (no camera in headless Chrome)',
      },
      {
        id: 'Get receiver signature',
        skip: 'signature pad is a WebView canvas - drawing cannot be automated reliably',
      },
      ...['Seal Intact', 'On-Time Unload', 'Verified by Gate', 'Payment Received'].map((chip) => ({
        id: `Quick status chip: ${chip}`,
        act: async (p: Page) => {
          await visBtn(p, chip).click();
          record('e-POD', 'note', `${chip} chip: selected state is icon/style-only, not exposed to the DOM`);
        },
      })),
      {
        id: 'Report Cargo Shortage toggle (expand)',
        act: async (p) => {
          await visBtn(p, 'Report cargo shortage or damage, optional').click();
          await expect(visLabel(p, 'Short quantity in tons or boxes')).toBeVisible();
        },
      },
      {
        id: 'Report Cargo Shortage toggle (collapse)',
        open: async (p) => {
          await openEPod(p);
          await visBtn(p, 'Report cargo shortage or damage, optional').click();
        },
        act: async (p) => {
          await visBtn(p, 'Hide cargo issues').click();
          await expect(visLabel(p, 'Short quantity in tons or boxes')).toHaveCount(0);
        },
      },
      {
        id: 'Confirm delivery & close trip',
        act: async (p) => {
          await visLabel(p, 'Consignee Name').fill('Ravi Kumar');
          await visRadio(p, '4-Digit OTP').click();
          await visLabel(p, 'Delivery OTP').fill('1234');
          await visBtn(p, 'Confirm delivery and close trip').click();
          await expect.poll(() => log.pod.length).toBe(1);
          expect(log.pod[0]).toContain('1234');
          expect(log.pod[0]).toContain('Ravi Kumar');
        },
      },
    ], pageErrors);
  });

  test('active navigation (extra reachable screen): steps, kharcha modal, support', async ({ page }) => {
    requireDist();
    await installBackend(page, { trips: 'active' });
    await mockRealtime(page);
    await injectAuth(page);

    await sweep(page, 'Active Navigation', openActiveNav, [
      {
        id: 'Go back',
        act: async (p) => {
          await p.getByRole('button', { name: 'Go back' }).filter({ visible: true }).first().click();
          await expect(p.getByText('TRIPS', { exact: true }).filter({ visible: true }).first()).toBeVisible();
        },
      },
      {
        id: 'Step 1: Pickup tab',
        act: async (p) => {
          await visTab(p, 'Step 1: Pickup').click();
          await expect(p.getByText('STEP 1: EN ROUTE TO LOADING')).toBeVisible();
        },
      },
      {
        id: 'Step 2: Transit tab (locked)',
        act: async (p) => {
          await visTab(p, 'Step 2: Transit').click();
          // locked: Alert is a no-op on web, stage stays on step 1
          await expect(p.getByText('STEP 1: EN ROUTE TO LOADING')).toBeVisible();
          record('Active Navigation', 'note', 'locked step Alert is a no-op on web');
        },
      },
      {
        id: 'Step 3: e-POD tab (locked)',
        act: async (p) => {
          await visTab(p, 'Step 3: e-POD delivery').click();
          await expect(p.getByText('STEP 1: EN ROUTE TO LOADING')).toBeVisible();
          record('Active Navigation', 'note', 'locked step Alert is a no-op on web');
        },
      },
      {
        id: 'Navigate to pickup (external maps)',
        skip: 'opens an external maps app/URL - system action',
      },
      {
        id: 'Add highway expense (opens modal)',
        act: async (p) => {
          await visBtn(p, 'Add highway expense').click();
          await expect(p.getByText('Add Highway Expense')).toBeVisible();
        },
      },
      ...['Diesel', 'Toll', 'Food', 'Other'].map((cat) => ({
        id: `Kharcha category: ${cat}`,
        open: async (p: Page) => {
          await openActiveNav(p);
          await visBtn(p, 'Add highway expense').click();
        },
        act: async (p: Page) => {
          await visRadio(p, `${cat} expense category`).click();
          record('Active Navigation', 'note', `${cat} category: selection is style-only, not exposed to the DOM`);
        },
      })),
      ...['500', '1000', '2000', '3500'].map((amt) => ({
        id: `Kharcha quick amount: ₹${amt}`,
        open: async (p: Page) => {
          await openActiveNav(p);
          await visBtn(p, 'Add highway expense').click();
        },
        act: async (p: Page) => {
          await visBtn(p, `Set expense amount to ${amt} rupees`).click();
          await expect(visLabel(p, 'Expense amount in rupees')).toHaveValue(amt);
        },
      })),
      {
        id: 'Kharcha: SAVE EXPENSE',
        open: async (p) => {
          await openActiveNav(p);
          await visBtn(p, 'Add highway expense').click();
        },
        act: async (p) => {
          await visBtn(p, 'Set expense amount to 500 rupees').click();
          await visText(p, 'SAVE EXPENSE').click();
          await expect(p.getByText('Expense saved to passbook!')).toBeVisible();
        },
      },
      {
        id: 'Kharcha: close form',
        skip: 'icon-only close button with no accessible label - no selectable handle',
      },
      {
        id: 'Open support',
        act: async (p) => {
          await visBtn(p, 'Open support').click();
          await expect(p.getByText('NEW REQUEST', { exact: true })).toBeVisible();
        },
      },
      {
        id: 'Primary footer action (CONFIRM LOADED & START TRANSIT)',
        act: async (p) => {
          await visBtn(p, 'CONFIRM LOADED & START TRANSIT').click();
          // Confirmation is an Alert, a no-op on web: the stage must not move.
          await expect(p.getByText('STEP 1: EN ROUTE TO LOADING')).toBeVisible();
          record('Active Navigation', 'note', 'primary action confirm Alert is a no-op on web');
        },
      },
      {
        id: 'SOS button (opens confirm modal)',
        act: async (p) => {
          await p.getByTestId('driver-sos-button').click();
          await expect(p.getByText('Trigger Emergency SOS?')).toBeVisible();
        },
      },
      {
        id: 'SOS confirm (send, API mocked)',
        open: async (p) => {
          await openActiveNav(p);
          await p.getByTestId('driver-sos-button').click();
          await expect(p.getByText('Trigger Emergency SOS?')).toBeVisible();
        },
        act: async (p) => {
          // The API is mocked in this harness, so no real SOS is dispatched.
          const sosRequest = p.waitForRequest(
            (r) => r.url().includes('/api/v1/sos') && r.method() === 'POST'
          );
          await p.getByTestId('sos-confirm-button').click();
          await sosRequest;
        },
      },
      {
        id: 'SOS cancel',
        open: async (p) => {
          await openActiveNav(p);
          await p.getByTestId('driver-sos-button').click();
        },
        act: async (p) => {
          await p.getByTestId('sos-cancel-button').click();
          await expect(p.getByText('Trigger Emergency SOS?')).toHaveCount(0);
        },
      },
    ], pageErrors);
  });

  test('manager cockpit: dashboard, fleet, live trips, approvals', async ({ page }) => {
    requireDist();
    const { log } = await installBackend(page, { pendingExpense: true });
    await mockRealtime(page);
    await injectManagerAuth(page);

    await sweep(page, 'Manager', bootManager, [
      {
        id: 'Bottom tab: Fleet',
        act: async (p) => {
          await p.getByTestId('tab-manager-fleet').click();
          await expect(p.getByText('MH12XY0001')).toBeVisible();
        },
      },
      {
        id: 'Bottom tab: Live Trips',
        act: async (p) => {
          await p.getByTestId('tab-manager-trips').click();
          await expect(p.getByText('Control Tower Live Trips')).toBeVisible();
        },
      },
      {
        id: 'Bottom tab: Approvals',
        act: async (p) => {
          await p.getByTestId('tab-manager-approvals').click();
          await expect(p.getByText('Driver Kharcha Approvals')).toBeVisible();
        },
      },
      {
        id: 'Bottom tab: Dashboard',
        act: async (p) => {
          await p.getByTestId('tab-manager-dashboard').click();
          await expect(p.getByText('Fleet Overview Today')).toBeVisible();
        },
      },
      {
        id: 'Switch to Driver Mode',
        act: async (p) => {
          await p.getByTestId('switch-to-driver-mode').click();
          await expect(p.getByText('TRIPS', { exact: true }).filter({ visible: true }).first()).toBeVisible();
        },
      },
      {
        id: 'KPI card: Active Trips',
        act: async (p) => {
          await p.getByTestId('kpi-card-active-trips').click();
          await expect(p.getByText('Control Tower Live Trips')).toBeVisible();
        },
      },
      {
        id: 'KPI card: Available Fleet',
        act: async (p) => {
          await p.getByTestId('kpi-card-available-vehicles').click();
          await expect(p.getByText('MH12XY0001')).toBeVisible();
        },
      },
      {
        id: 'KPI card: Kharcha Pending',
        act: async (p) => {
          await p.getByTestId('kpi-card-pending-approvals').click();
          await expect(p.getByText('Driver Kharcha Approvals')).toBeVisible();
        },
      },
      {
        id: 'Quick jump: Control Tower Live Trips',
        act: async (p) => {
          await visText(p, 'Control Tower Live Trips').click();
          await expect(p.getByText('Active dispatch monitoring & telemetry')).toBeVisible();
        },
      },
      {
        id: 'Quick jump: Fleet Assets & Status',
        act: async (p) => {
          await visText(p, 'Fleet Assets & Status').click();
          await expect(p.getByText('MH12XY0001')).toBeVisible();
        },
      },
      {
        id: 'Quick jump: Driver Kharcha Approvals',
        act: async (p) => {
          await visText(p, 'Driver Kharcha Approvals').click();
          await expect(p.getByText('Verify receipts, fuel claims & toll expenses')).toBeVisible();
        },
      },
      {
        id: 'Fleet filter pills (All / Available / In Transit / Maintenance)',
        open: async (p) => {
          await bootManager(p);
          await p.getByTestId('tab-manager-fleet').click();
          await expect(p.getByText('MH12XY0001')).toBeVisible();
        },
        act: async (p) => {
          for (const pill of ['All Fleet', 'Available', 'In Transit', 'Maintenance']) {
            await visText(p, pill).click();
          }
          await expect(p.getByText('No Vehicles Found')).toBeVisible();
        },
      },
      {
        id: 'Fleet search: Clear search',
        open: async (p) => {
          await bootManager(p);
          await p.getByTestId('tab-manager-fleet').click();
        },
        act: async (p) => {
          await p.getByTestId('fleet-search-input').fill('MH12');
          await visBtn(p, 'Clear search').click();
          await expect(p.getByTestId('fleet-search-input')).toHaveValue('');
        },
      },
      {
        id: 'Approvals: Reject (opens modal)',
        open: async (p) => {
          await bootManager(p);
          await p.getByTestId('tab-manager-approvals').click();
        },
        act: async (p) => {
          await p.getByTestId(`reject-button-${PENDING_EXPENSE.id}`).click();
          await expect(p.getByText('Reject Expense Claim')).toBeVisible();
        },
      },
      {
        id: 'Reject modal: Cancel',
        open: async (p) => {
          await bootManager(p);
          await p.getByTestId('tab-manager-approvals').click();
          await p.getByTestId(`reject-button-${PENDING_EXPENSE.id}`).click();
        },
        act: async (p) => {
          await visText(p, 'Cancel').click();
          await expect(p.getByText('Reject Expense Claim')).toHaveCount(0);
        },
      },
      {
        id: 'Approvals: Approve',
        open: async (p) => {
          await bootManager(p);
          await p.getByTestId('tab-manager-approvals').click();
        },
        act: async (p) => {
          await p.getByTestId(`approve-button-${PENDING_EXPENSE.id}`).click();
          await expect.poll(() => log.approve.length).toBe(1);
          await expect(p.getByTestId(`expense-approval-card-${PENDING_EXPENSE.id}`)).toHaveCount(0);
        },
      },
      {
        id: 'Approvals: Reject → Confirm Reject',
        open: async (p) => {
          await bootManager(p);
          await p.getByTestId('tab-manager-approvals').click();
          await p.getByTestId(`reject-button-${PENDING_EXPENSE.id}`).click();
        },
        act: async (p) => {
          await p.getByTestId('reject-reason-input').fill('Receipt unreadable');
          await p.getByTestId('confirm-reject-btn').click();
          await expect.poll(() => log.reject.length).toBe(1);
          expect(log.reject[0]).toContain('Receipt unreadable');
        },
      },
      {
        id: 'Profile → Switch to Manager Cockpit',
        open: async (p) => {
          await bootManager(p);
          await p.getByTestId('switch-to-driver-mode').click();
          await expect(p.getByText('TRIPS', { exact: true }).filter({ visible: true }).first()).toBeVisible();
          await visLabel(p, 'Settings & Profile').click();
          await expect(p.getByTestId('switch-to-manager-mode-btn')).toBeVisible();
        },
        act: async (p) => {
          await p.getByTestId('switch-to-manager-mode-btn').click();
          await expect(p.getByText('MANAGER COCKPIT')).toBeVisible();
        },
      },
    ], pageErrors);
  });
});
