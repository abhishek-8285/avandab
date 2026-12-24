import * as SecureStore from 'expo-secure-store';
import { apiFetch } from '../src/services/apiClient';
import { useAuthStore } from '../src/stores/authStore';
import { useNoticeStore } from '../src/stores/noticeStore';

const globalFetch = global.fetch;

function response(status: number): Response {
  return { ok: status >= 200 && status < 300, status } as Response;
}

describe('apiFetch session expiry', () => {
  beforeEach(() => {
    useAuthStore.setState({
      token: 'tok-1',
      user: { id: 'u-1', name: 'Driver', role: 'driver', email: 'd@x.com' },
      isAuthenticated: true,
      isLoading: false,
    });
    useNoticeStore.setState({ notices: [], confirms: [] });
  });

  afterEach(() => {
    global.fetch = globalFetch;
  });

  test('401 on a bearer request clears session once and returns the response', async () => {
    global.fetch = jest.fn().mockResolvedValue(response(401)) as unknown as typeof fetch;

    const res = await apiFetch('https://api.test/trips', {
      headers: { Authorization: 'Bearer tok-1' },
    });

    expect(res.status).toBe(401);
    expect(useAuthStore.getState().token).toBeNull();
    expect(useAuthStore.getState().isAuthenticated).toBe(false);
    expect(useNoticeStore.getState().notices.map((n) => n.title)).toEqual(['Session expired']);
  });

  test('concurrent 401s show a single expiry notice', async () => {
    global.fetch = jest.fn().mockResolvedValue(response(401)) as unknown as typeof fetch;

    await Promise.all([
      apiFetch('https://api.test/a', { headers: { Authorization: 'Bearer tok-1' } }),
      apiFetch('https://api.test/b', { headers: new Headers({ Authorization: 'Bearer tok-1' }) }),
    ]);

    expect(useNoticeStore.getState().notices).toHaveLength(1);
  });

  test('401 without Authorization header is public and leaves the session alone', async () => {
    global.fetch = jest.fn().mockResolvedValue(response(401)) as unknown as typeof fetch;

    await apiFetch('https://api.test/auth/token', { method: 'POST' });

    expect(useAuthStore.getState().token).toBe('tok-1');
    expect(useNoticeStore.getState().notices).toHaveLength(0);
  });

  test('403 and 401-without-stored-token do not trigger logout', async () => {
    global.fetch = jest.fn().mockResolvedValue(response(403)) as unknown as typeof fetch;

    await apiFetch('https://api.test/forbidden', {
      headers: { authorization: 'Bearer tok-1' },
    });
    expect(useAuthStore.getState().token).toBe('tok-1');

    useAuthStore.setState({ token: null });
    global.fetch = jest.fn().mockResolvedValue(response(401)) as unknown as typeof fetch;
    await apiFetch('https://api.test/trips', { headers: { Authorization: 'Bearer old' } });
    expect(useNoticeStore.getState().notices).toHaveLength(0);
  });

  test('logout clears in-memory auth even when SecureStore deletion fails', async () => {
    (SecureStore.deleteItemAsync as jest.Mock).mockRejectedValueOnce(new Error('keychain locked'));

    await useAuthStore.getState().logout();

    expect(useAuthStore.getState().isAuthenticated).toBe(false);
    expect(useAuthStore.getState().token).toBeNull();
  });
});
