/* eslint-disable @typescript-eslint/no-require-imports -- jest.isolateModules needs runtime require */
// Coverage strengthening for CrashReporter (was ~64% stmts / 50% funcs):
// Sentry DSN parsing (valid + malformed), direct Sentry store transmission,
// context/stack edge cases, and the React Native global error handler.
const originalFetch = global.fetch;
const originalErrorUtils = (global as any).ErrorUtils;

function loadIsolated() {
  let crash: any;
  let analytics: any;
  jest.isolateModules(() => {
    analytics = require('../src/services/analytics').Analytics;
    crash = require('../src/services/crashReporter').CrashReporter;
  });
  return { crash, analytics };
}

describe('CrashReporter coverage', () => {
  beforeEach(() => {
    global.fetch = jest.fn().mockResolvedValue({ ok: true }) as any;
  });

  afterEach(() => {
    global.fetch = originalFetch;
    (global as any).ErrorUtils = originalErrorUtils;
    delete process.env.EXPO_PUBLIC_SENTRY_DSN;
  });

  test('a valid DSN posts an exception event to the Sentry store endpoint', () => {
    process.env.EXPO_PUBLIC_SENTRY_DSN = 'https://pubkey@sentry.example.com/99';
    const { crash, analytics } = loadIsolated();
    jest.spyOn(analytics, 'track').mockImplementation(() => {});

    crash.init();
    crash.reportError(new Error('boom'), { tripId: 't1' });

    expect(global.fetch).toHaveBeenCalledTimes(1);
    const [url, opts] = (global.fetch as jest.Mock).mock.calls[0];
    expect(url).toBe(
      'https://sentry.example.com/api/99/store/?sentry_version=7&sentry_key=pubkey&sentry_client=avandab-mobile/1.0.0'
    );
    const body = JSON.parse(opts.body);
    expect(body.platform).toBe('javascript');
    expect(body.level).toBe('error');
    expect(body.extra).toEqual({ tripId: 't1' });
    expect(body.exception.values[0]).toMatchObject({ type: 'Error', value: 'boom' });
    expect(body.exception.values[0].stacktrace.frames[0].filename).toBe('bundle.js');
    expect(typeof body.exception.values[0].stacktrace.frames[0].function).toBe('string');
  });

  test('a malformed DSN disables Sentry transmission but still tracks the exception', () => {
    process.env.EXPO_PUBLIC_SENTRY_DSN = 'not-a-valid-url';
    const { crash, analytics } = loadIsolated();
    const track = jest.spyOn(analytics, 'track').mockImplementation(() => {});

    crash.init();
    crash.reportError(new Error('boom'));

    expect(global.fetch).not.toHaveBeenCalled();
    expect(track).toHaveBeenCalledWith('$exception', expect.objectContaining({ $exception_message: 'boom' }));
  });

  test('without a DSN nothing is transmitted to Sentry', () => {
    const { crash, analytics } = loadIsolated();
    jest.spyOn(analytics, 'track').mockImplementation(() => {});

    crash.init();
    crash.reportError('plain string failure');

    expect(global.fetch).not.toHaveBeenCalled();
  });

  test('a rejected Sentry POST is swallowed (no unhandled rejection)', async () => {
    process.env.EXPO_PUBLIC_SENTRY_DSN = 'https://k@sentry.example.com/1';
    (global.fetch as jest.Mock).mockRejectedValue(new Error('network down'));
    const { crash, analytics } = loadIsolated();
    jest.spyOn(analytics, 'track').mockImplementation(() => {});

    crash.init();
    expect(() => crash.reportError(new Error('boom'))).not.toThrow();
    await Promise.resolve();
  });

  test('an error without a stack omits the stacktrace and an absent context becomes {}', () => {
    process.env.EXPO_PUBLIC_SENTRY_DSN = 'https://k@sentry.example.com/2';
    const { crash, analytics } = loadIsolated();
    jest.spyOn(analytics, 'track').mockImplementation(() => {});

    const err = new Error('no stack');
    err.stack = undefined;
    crash.init();
    crash.reportError(err);

    const body = JSON.parse((global.fetch as jest.Mock).mock.calls[0][1].body);
    expect(body.exception.values[0].stacktrace).toBeUndefined();
    expect(body.extra).toEqual({});
  });

  test('a single-line stack falls back to the "unknown" frame function', () => {
    process.env.EXPO_PUBLIC_SENTRY_DSN = 'https://k@sentry.example.com/3';
    const { crash, analytics } = loadIsolated();
    jest.spyOn(analytics, 'track').mockImplementation(() => {});

    const err = new Error('one line');
    err.stack = 'Error: one line';
    crash.init();
    crash.reportError(err);

    const body = JSON.parse((global.fetch as jest.Mock).mock.calls[0][1].body);
    expect(body.exception.values[0].stacktrace.frames[0].function).toBe('unknown');
  });

  test('the global error handler reports fatal errors and forwards to the default handler', () => {
    const defaultHandler = jest.fn();
    const setGlobalHandler = jest.fn();
    (global as any).ErrorUtils = { getGlobalHandler: () => defaultHandler, setGlobalHandler };
    const { crash, analytics } = loadIsolated();
    const track = jest.spyOn(analytics, 'track').mockImplementation(() => {});

    crash.init();
    const handler = setGlobalHandler.mock.calls[0][0];
    const err = new Error('fatal crash');
    handler(err, true);

    expect(track).toHaveBeenCalledWith(
      '$exception',
      expect.objectContaining({ $exception_message: 'fatal crash', isFatal: true, source: 'globalHandler' })
    );
    expect(defaultHandler).toHaveBeenCalledWith(err, true);
  });

  test('the global handler works when no default handler is available', () => {
    const setGlobalHandler = jest.fn();
    (global as any).ErrorUtils = { setGlobalHandler };
    const { crash, analytics } = loadIsolated();
    jest.spyOn(analytics, 'track').mockImplementation(() => {});

    crash.init();
    const handler = setGlobalHandler.mock.calls[0][0];

    expect(() => handler(new Error('non-fatal'), false)).not.toThrow();
  });

  test('init is safe when ErrorUtils cannot set a global handler', () => {
    (global as any).ErrorUtils = { getGlobalHandler: () => jest.fn() };
    const { crash } = loadIsolated();

    expect(() => crash.init()).not.toThrow();
    expect(() => crash.init()).not.toThrow(); // idempotent
  });

  test('does not warn to the console when __DEV__ is false', () => {
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => {});
    const devDescriptor = Object.getOwnPropertyDescriptor(global, '__DEV__');
    Object.defineProperty(global, '__DEV__', { value: false, configurable: true, writable: true });
    try {
      const { crash, analytics } = loadIsolated();
      jest.spyOn(analytics, 'track').mockImplementation(() => {});

      crash.reportError(new Error('quiet'));

      expect(warn).not.toHaveBeenCalled();
    } finally {
      if (devDescriptor) Object.defineProperty(global, '__DEV__', devDescriptor);
    }
  });
});
