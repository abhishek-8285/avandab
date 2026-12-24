import { useAuthStore } from '../stores/authStore';
import { notify } from '../stores/noticeStore';

function hasAuthorizationHeader(init?: RequestInit): boolean {
  const headers = init?.headers;
  if (!headers) return false;
  if (Array.isArray(headers)) {
    return headers.some(([key]) => key.toLowerCase() === 'authorization');
  }
  if (typeof (headers as Headers).forEach === 'function') {
    let found = false;
    (headers as Headers).forEach((_value, key) => {
      if (key.toLowerCase() === 'authorization') found = true;
    });
    return found;
  }
  return Object.keys(headers as Record<string, string>).some(
    (key) => key.toLowerCase() === 'authorization'
  );
}

let expiryHandling: Promise<void> | null = null;

/**
 * Fetch wrapper for authenticated API calls: a 401 on a bearer request means
 * the session is dead, so clear it once and route back to login. Public calls
 * (no Authorization header) keep their normal 401 handling.
 */
export async function apiFetch(url: string, init?: RequestInit): Promise<Response> {
  const response = await fetch(url, init);
  if (
    response.status === 401 &&
    hasAuthorizationHeader(init) &&
    useAuthStore.getState().token
  ) {
    if (!expiryHandling) {
      expiryHandling = (async () => {
        notify({
          title: 'Session expired',
          message: 'Please sign in again.',
          tone: 'warning',
        });
        await useAuthStore.getState().logout();
      })().finally(() => {
        expiryHandling = null;
      });
    }
    await expiryHandling;
  }
  return response;
}
