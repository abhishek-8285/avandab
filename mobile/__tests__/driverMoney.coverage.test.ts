// Coverage strengthening for driverMoney (was ~43% stmts / 34% branches):
// settlements/advances empty + forbidden + error paths, advance POST failure,
// payout-rail mapping/defaults, payout-account verification, and auth headers.
import {
  getAdvanceRequests,
  getDriverBalance,
  getDriverPayouts,
  getDriverSettlements,
  requestAdvance,
  verifyPayoutAccount,
} from '../src/services/driverMoney';
import { useAuthStore } from '../src/stores/authStore';

const globalFetch = global.fetch;

const ok = (body: unknown, status = 200) =>
  ({ ok: true, status, json: async () => body }) as any;
const fail = (status: number, statusText = '') =>
  ({ ok: false, status, statusText, json: async () => ({}) }) as any;

const lastRequest = () => (global.fetch as jest.Mock).mock.calls[0];

describe('driverMoney coverage', () => {
  beforeEach(() => {
    useAuthStore.setState({ token: 'tok' });
  });

  afterEach(() => {
    global.fetch = globalFetch;
  });

  test('sends bearer auth when a token exists', async () => {
    global.fetch = jest.fn().mockResolvedValue(ok({ running_balance: 10 })) as any;

    await expect(getDriverBalance()).resolves.toEqual({ running_balance: 10 });

    const [url, opts] = lastRequest();
    expect(url).toBe('https://avandab.com/api/driver/balance');
    expect(opts.headers.Authorization).toBe('Bearer tok');
  });

  test('balance: forbidden/not-found return null, server error throws', async () => {
    global.fetch = jest.fn().mockResolvedValue(fail(403)) as any;
    await expect(getDriverBalance()).resolves.toBeNull();

    global.fetch = jest.fn().mockResolvedValue(fail(404)) as any;
    await expect(getDriverBalance()).resolves.toBeNull();

    global.fetch = jest.fn().mockResolvedValue(fail(500)) as any;
    await expect(getDriverBalance()).rejects.toThrow('balance fetch failed (500)');
  });

  test('omits auth header when no token is stored', async () => {
    useAuthStore.setState({ token: null });
    global.fetch = jest.fn().mockResolvedValue(ok({ running_balance: 0 })) as any;

    await getDriverBalance();

    const [, opts] = lastRequest();
    expect(opts.headers.Authorization).toBeUndefined();
  });

  test('settlements: forbidden/not-found return [], server error throws', async () => {
    global.fetch = jest.fn().mockResolvedValue(fail(403)) as any;
    await expect(getDriverSettlements()).resolves.toEqual([]);

    global.fetch = jest.fn().mockResolvedValue(fail(404)) as any;
    await expect(getDriverSettlements()).resolves.toEqual([]);

    global.fetch = jest.fn().mockResolvedValue(fail(500)) as any;
    await expect(getDriverSettlements()).rejects.toThrow('settlements fetch failed (500)');
  });

  test('settlements: returns list and defaults a missing key to []', async () => {
    global.fetch = jest.fn().mockResolvedValue(ok({ settlements: [{ id: 's1' }] })) as any;
    await expect(getDriverSettlements()).resolves.toEqual([{ id: 's1' }]);

    global.fetch = jest.fn().mockResolvedValue(ok({})) as any;
    await expect(getDriverSettlements()).resolves.toEqual([]);
  });

  test('advances: forbidden/not-found return [], server error throws', async () => {
    global.fetch = jest.fn().mockResolvedValue(fail(403)) as any;
    await expect(getAdvanceRequests()).resolves.toEqual([]);

    global.fetch = jest.fn().mockResolvedValue(fail(404)) as any;
    await expect(getAdvanceRequests()).resolves.toEqual([]);

    global.fetch = jest.fn().mockResolvedValue(fail(502)) as any;
    await expect(getAdvanceRequests()).rejects.toThrow('advances fetch failed (502)');
  });

  test('advances: returns list and defaults a missing key to []', async () => {
    global.fetch = jest.fn().mockResolvedValue(ok({ advances: [{ id: 'a1' }] })) as any;
    await expect(getAdvanceRequests()).resolves.toEqual([{ id: 'a1' }]);

    global.fetch = jest.fn().mockResolvedValue(ok({})) as any;
    await expect(getAdvanceRequests()).resolves.toEqual([]);
  });

  test('requestAdvance posts JSON and throws on non-201', async () => {
    global.fetch = jest.fn().mockResolvedValue(ok({ id: 'a1', status: 'pending' }, 201)) as any;
    await expect(requestAdvance({ amount: 100, reason: 'fuel' })).resolves.toEqual({ id: 'a1', status: 'pending' });

    const [, opts] = lastRequest();
    expect(opts.method).toBe('POST');
    expect(JSON.parse(opts.body)).toEqual({ amount: 100, reason: 'fuel' });

    global.fetch = jest.fn().mockResolvedValue(fail(422)) as any;
    await expect(requestAdvance({ amount: 100, reason: 'fuel' })).rejects.toThrow('advance request failed (422)');
  });

  test('payouts: forbidden/not-found return null, server error throws', async () => {
    global.fetch = jest.fn().mockResolvedValue(fail(403)) as any;
    await expect(getDriverPayouts()).resolves.toBeNull();

    global.fetch = jest.fn().mockResolvedValue(fail(404)) as any;
    await expect(getDriverPayouts()).resolves.toBeNull();

    global.fetch = jest.fn().mockResolvedValue(fail(500)) as any;
    await expect(getDriverPayouts()).rejects.toThrow('payouts fetch failed (500)');
  });

  test('payouts: maps the payload and fills defaults for missing fields', async () => {
    const full = {
      rail_enabled: true,
      account: { masked: '****1234', bank_name: 'HDFC', ifsc: 'HDFC0001', verification_status: 'verified' },
      payouts: [{ id: 'p1', amount: 1000, status: 'paid' }],
    };
    global.fetch = jest.fn().mockResolvedValue(ok(full)) as any;
    await expect(getDriverPayouts()).resolves.toEqual(full);

    global.fetch = jest.fn().mockResolvedValue(ok({})) as any;
    await expect(getDriverPayouts()).resolves.toEqual({ rail_enabled: false, account: null, payouts: [] });
  });

  test('verifyPayoutAccount: returns json on success, throws on failure', async () => {
    global.fetch = jest.fn().mockResolvedValue(ok({ status: 'penny_drop_pending', reference: 'ref1' })) as any;
    await expect(verifyPayoutAccount()).resolves.toEqual({ status: 'penny_drop_pending', reference: 'ref1' });

    const [url, opts] = lastRequest();
    expect(url).toBe('https://avandab.com/api/v1/drivers/me/payout-account/verify');
    expect(opts.method).toBe('POST');
    expect(opts.headers.Authorization).toBe('Bearer tok');

    global.fetch = jest.fn().mockResolvedValue(fail(409)) as any;
    await expect(verifyPayoutAccount()).rejects.toThrow('payout verification failed (409)');
  });
});
