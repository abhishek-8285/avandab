// Coverage strengthening for SOSService (was ~75% stmts / 48% branches):
// auth header fallbacks, server rejection paths (queued vs failed), response
// parse failures, and every retryPendingSOS outcome (success, auth fail,
// server error, offline).
import { SOSService } from '../src/services/sosService';
import { commandQueue } from '../src/core/sync/commandQueue';
import { useAuthStore } from '../src/stores/authStore';
import AsyncStorage from '@react-native-async-storage/async-storage';

describe('SOSService coverage', () => {
  let sos: SOSService;
  const originalFetch = global.fetch;

  const ok = (body: unknown, status = 201) =>
    ({ ok: true, status, json: async () => body }) as any;
  const fail = (status: number, body: unknown = {}, statusText = '') =>
    ({ ok: false, status, statusText, json: async () => body }) as any;

  beforeEach(async () => {
    await AsyncStorage.clear();
    await commandQueue.saveCommands([]);
    sos = new SOSService();
    useAuthStore.setState({ token: 'store-token' });
    global.fetch = jest.fn();
  });

  afterEach(() => {
    global.fetch = originalFetch;
  });

  const enqueueSOS = (id: string) =>
    commandQueue.enqueueCommand('SOS', { command_id: id, latitude: 1, longitude: 2 }, id);

  test('403 fails closed exactly like 401', async () => {
    (global.fetch as jest.Mock).mockResolvedValue(fail(403));

    const result = await sos.triggerSOS({ latitude: 1, longitude: 2, tokenOverride: 'expired' });

    expect(result).toMatchObject({
      success: false,
      queued: false,
      error: 'Authentication failed',
      message: 'Authentication failed. Please re-login to deliver SOS.',
    });
    const [cmd] = await commandQueue.getCommands();
    expect(cmd.state).toBe('FAILED');
    expect(cmd.errorMessage).toBe('Auth failed (403): Please re-login');
  });

  test('uses the auth-store token when no override is given', async () => {
    (global.fetch as jest.Mock).mockResolvedValue(ok({ sos_id: 'sos1', message: 'alerted' }));

    const result = await sos.triggerSOS({ latitude: 12.9, longitude: 77.5 });

    expect(result).toMatchObject({ success: true, queued: false, sosId: 'sos1', message: 'alerted' });
    const [, opts] = (global.fetch as jest.Mock).mock.calls[0];
    expect(opts.headers.Authorization).toBe('Bearer store-token');
  });

  test('sends no Authorization header when neither override nor store token exists', async () => {
    useAuthStore.setState({ token: null });
    (global.fetch as jest.Mock).mockResolvedValue(ok({}));

    await sos.triggerSOS({ latitude: 12.9, longitude: 77.5 });

    const [, opts] = (global.fetch as jest.Mock).mock.calls[0];
    expect(opts.headers.Authorization).toBeUndefined();
  });

  test('a successful response without message uses the default and has no sosId', async () => {
    (global.fetch as jest.Mock).mockResolvedValue(ok({}));

    const result = await sos.triggerSOS({ latitude: 1, longitude: 2 });

    expect(result.sosId).toBeUndefined();
    expect(result.message).toBe('Emergency response team has been alerted.');
    expect(result.queued).toBe(false);
  });

  test('server rejection keeps the SOS queued as PENDING with the server message', async () => {
    (global.fetch as jest.Mock).mockResolvedValue(fail(500, { message: 'db down' }));

    const result = await sos.triggerSOS({ latitude: 1, longitude: 2 });

    expect(result).toMatchObject({ success: true, queued: true });
    const [cmd] = await commandQueue.getCommands();
    expect(cmd.state).toBe('PENDING');
    expect(cmd.errorMessage).toBe('db down');
  });

  test('server rejection falls back to error field then HTTP status', async () => {
    (global.fetch as jest.Mock).mockResolvedValue(fail(502, { error: 'bad gateway' }));
    await sos.triggerSOS({ latitude: 1, longitude: 2 });
    expect((await commandQueue.getCommands())[0].errorMessage).toBe('bad gateway');

    await commandQueue.saveCommands([]);
    (global.fetch as jest.Mock).mockResolvedValue(fail(503, {}, 'Service Unavailable'));
    await sos.triggerSOS({ latitude: 1, longitude: 2 });
    expect((await commandQueue.getCommands())[0].errorMessage).toBe('HTTP 503');
  });

  test('unparseable error body falls back to statusText', async () => {
    (global.fetch as jest.Mock).mockResolvedValue({
      ok: false,
      status: 504,
      statusText: 'Gateway Timeout',
      json: async () => {
        throw new Error('not json');
      },
    });

    await sos.triggerSOS({ latitude: 1, longitude: 2 });

    expect((await commandQueue.getCommands())[0].errorMessage).toBe('Gateway Timeout');
  });

  test('a failed response parse on success is treated as offline and stays queued', async () => {
    (global.fetch as jest.Mock).mockResolvedValue({
      ok: true,
      status: 201,
      json: async () => {
        throw new Error('truncated body');
      },
    });

    const result = await sos.triggerSOS({ latitude: 1, longitude: 2 });

    expect(result).toMatchObject({ success: true, queued: true });
    expect(result.message).toContain('offline');
    const [cmd] = await commandQueue.getCommands();
    expect(cmd.state).toBe('PENDING');
    expect(cmd.errorMessage).toBe('truncated body');
  });

  test('a network rejection without a message records "Network unreachable"', async () => {
    (global.fetch as jest.Mock).mockRejectedValue({});

    const result = await sos.triggerSOS({ latitude: 1, longitude: 2 });

    expect(result.queued).toBe(true);
    expect((await commandQueue.getCommands())[0].errorMessage).toBe('Network unreachable');
  });

  test('retry with no pending SOS returns zeroes and never calls the network', async () => {
    await expect(sos.retryPendingSOS()).resolves.toEqual({ synced: 0, failed: 0, pending: 0 });
    expect(global.fetch).not.toHaveBeenCalled();
  });

  test('retry syncs pending SOS using the stored token', async () => {
    await enqueueSOS('sos-a');
    (global.fetch as jest.Mock).mockResolvedValue(ok({ sos_id: 'server-a' }, 200));

    await expect(sos.retryPendingSOS()).resolves.toEqual({ synced: 1, failed: 0, pending: 0 });

    const [, opts] = (global.fetch as jest.Mock).mock.calls[0];
    expect(opts.headers.Authorization).toBe('Bearer store-token');
    const [cmd] = await commandQueue.getCommands();
    expect(cmd.state).toBe('SYNCED');
    expect(cmd.response).toEqual({ sos_id: 'server-a' });
  });

  test('retry marks 401 as FAILED, keeps going, and leaves no pending SOS', async () => {
    await enqueueSOS('sos-a');
    await enqueueSOS('sos-b');
    (global.fetch as jest.Mock)
      .mockResolvedValueOnce(fail(401))
      .mockResolvedValueOnce(ok({ sos_id: 'server-b' }, 200));

    await expect(sos.retryPendingSOS('override')).resolves.toEqual({ synced: 1, failed: 1, pending: 0 });

    const commands = await commandQueue.getCommands();
    expect(commands[0].state).toBe('FAILED');
    expect(commands[0].errorMessage).toBe('Auth failed (401)');
    expect(commands[1].state).toBe('SYNCED');
  });

  test('retry stops on a server error, leaving both commands pending', async () => {
    await enqueueSOS('sos-a');
    await enqueueSOS('sos-b');
    (global.fetch as jest.Mock).mockResolvedValue(fail(500));

    // The rejected command goes back to PENDING, so both count as pending.
    await expect(sos.retryPendingSOS()).resolves.toEqual({ synced: 0, failed: 1, pending: 2 });

    expect(global.fetch).toHaveBeenCalledTimes(1);
    const commands = await commandQueue.getCommands();
    expect(commands[0].state).toBe('PENDING');
    expect(commands[0].errorMessage).toBe('Server error 500');
    expect(commands[1].state).toBe('PENDING');
  });

  test('retry stops when the network is still offline', async () => {
    await enqueueSOS('sos-a');
    await enqueueSOS('sos-b');
    (global.fetch as jest.Mock).mockRejectedValue(new Error('offline'));

    await expect(sos.retryPendingSOS()).resolves.toEqual({ synced: 0, failed: 1, pending: 2 });

    expect(global.fetch).toHaveBeenCalledTimes(1);
    expect((await commandQueue.getCommands())[0].errorMessage).toBe('offline');
  });

  test('retry omits auth header without a token and records a generic network error', async () => {
    useAuthStore.setState({ token: null });
    await enqueueSOS('sos-a');
    (global.fetch as jest.Mock).mockRejectedValue({});

    await expect(sos.retryPendingSOS()).resolves.toEqual({ synced: 0, failed: 1, pending: 1 });

    const [, opts] = (global.fetch as jest.Mock).mock.calls[0];
    expect(opts.headers.Authorization).toBeUndefined();
    expect((await commandQueue.getCommands())[0].errorMessage).toBe('Network connection failed');
  });

  test('getPendingSOS only returns SOS commands', async () => {
    await enqueueSOS('sos-a');
    await commandQueue.enqueueCommand('PAYMENT', { amount: 10 }, 'pay-a');

    const pending = await sos.getPendingSOS();

    expect(pending).toHaveLength(1);
    expect(pending[0].commandId).toBe('sos-a');
  });
});
