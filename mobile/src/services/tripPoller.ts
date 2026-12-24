import { getApiBaseURL } from '../constants/network';
import { apiFetch } from './apiClient';
import { useAuthStore } from '../stores/authStore';
import { RetryableOperation } from '../utils/retry';
import { NotificationService } from './notificationService';

interface PendingOffer {
  id: string;
}

export interface TripAcceptedEvent {
  tripId: string;
}

type TripAcceptedListener = (event: TripAcceptedEvent) => void;

export interface TripPollerOptions {
  assignMaxRetries?: number;
  assignBaseDelayMs?: number;
}

// Hermes may lack crypto.randomUUID — fall back to a manual RFC 4122 v4 impl.
function generateUuid(): string {
  const g = globalThis as { crypto?: { randomUUID?: () => string } };
  if (g.crypto && typeof g.crypto.randomUUID === 'function') {
    return g.crypto.randomUUID();
  }
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (c) => {
    const r = (Math.random() * 16) | 0;
    const v = c === 'x' ? r : (r & 0x3) | 0x8;
    return v.toString(16);
  });
}

/**
 * Autonomous dispatch-acceptance loop: polls the driver's pending dispatch
 * offers every interval and accepts each one through the driver command API
 * (ACCEPT_OFFER), which is the tenant-scoped, permission-correct path for a
 * driver session. All failures are swallowed + warned — never crashes.
 *
 * It deliberately does not POST to /trips/{id}/assign-driver: that is the
 * dispatcher endpoint (requires trips:assign, which drivers must not hold)
 * and it polls a status no trip can have. Offers are the real driver
 * dispatch contract (GET /drivers/me/offers → POST /drivers/me/commands).
 */
class TripPollerService {
  private pollTimer: ReturnType<typeof setInterval> | null = null;
  private isPolling = false;
  private lastPollAt: number | null = null;
  private acceptedCount = 0;
  private acceptedOfferIds: Set<string> = new Set();
  private commandIds: Map<string, string> = new Map();
  private listeners: Set<TripAcceptedListener> = new Set();
  private assignMaxRetries = 3;
  private assignBaseDelayMs = 5000;

  // driverId is kept for call-site compatibility (App.tsx passes the active
  // id); offers and commands are resolved server-side from the bearer token.
  start(_driverId?: string, intervalMs = 30000, options: TripPollerOptions = {}): void {
    if (this.pollTimer) return;
    this.assignMaxRetries = options.assignMaxRetries ?? 3;
    this.assignBaseDelayMs = options.assignBaseDelayMs ?? 5000;
    this.pollTimer = setInterval(() => {
      void this.pollOnce();
    }, intervalMs);
    console.log(`[TRIP POLLER] Dispatch-offer polling started (${intervalMs / 1000}s interval)`);
  }

  stop(): void {
    if (this.pollTimer) {
      clearInterval(this.pollTimer);
      this.pollTimer = null;
      console.log('[TRIP POLLER] Dispatch-offer polling stopped');
    }
  }

  getStatus(): { running: boolean; lastPollAt: number | null; acceptedCount: number } {
    return {
      running: this.pollTimer !== null,
      lastPollAt: this.lastPollAt,
      acceptedCount: this.acceptedCount,
    };
  }

  onTripAccepted(listener: TripAcceptedListener): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  /** Test/diagnostic hook: full state reset including the timer. */
  reset(): void {
    this.stop();
    this.isPolling = false;
    this.lastPollAt = null;
    this.acceptedCount = 0;
    this.acceptedOfferIds.clear();
    this.commandIds.clear();
    this.listeners.clear();
  }

  // One command id per offer, generated once and reused across retries/polls
  // so the server-side command ledger stays idempotent.
  private getCommandId(offerId: string): string {
    let key = this.commandIds.get(offerId);
    if (!key) {
      key = generateUuid();
      this.commandIds.set(offerId, key);
    }
    return key;
  }

  private emitAccepted(event: TripAcceptedEvent): void {
    this.listeners.forEach((fn) => {
      try {
        fn(event);
      } catch {
        // listener errors never break the poll loop
      }
    });
  }

  private async pollOnce(): Promise<void> {
    if (this.isPolling) return;
    this.isPolling = true;
    try {
      const token = useAuthStore.getState().token;
      const res = await apiFetch(`${getApiBaseURL()}/api/v1/drivers/me/offers`, {
        headers: {
          Accept: 'application/json',
          ...(token ? { Authorization: `Bearer ${token}` } : {}),
        },
      });
      if (!res.ok) {
        if (res.status === 401) {
          // Bearer rejected: the session is dead. Drop to login instead of
          // polling a dead token forever behind an "Online" badge.
          useAuthStore.getState().logout();
          return;
        }
        console.warn(`[TRIP POLLER] Offer poll failed: HTTP ${res.status}`);
        return;
      }
      const data: unknown = await res.json();
      const offers = this.extractOffers(data);
      for (const offer of offers) {
        await this.accept(offer.id, token);
      }
    } catch (err) {
      // Never let the loop crash
      console.warn('[TRIP POLLER] Offer poll failed:', err instanceof Error ? err.message : err);
    } finally {
      this.lastPollAt = Date.now();
      this.isPolling = false;
    }
  }

  // Tolerate array root or {offers: []} / {data: []} envelope shapes.
  private extractOffers(data: unknown): PendingOffer[] {
    let raw: unknown = data;
    if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
      const obj = raw as Record<string, unknown>;
      raw = Array.isArray(obj.offers) ? obj.offers : Array.isArray(obj.data) ? obj.data : [];
    }
    if (!Array.isArray(raw)) return [];
    return raw.filter((o): o is PendingOffer => !!o && typeof (o as PendingOffer).id === 'string');
  }

  /**
   * Accept one offer via the driver command API.
   * Resolves to null when the server reports a terminal rejection (offer
   * expired/taken/already answered) so retries stop; otherwise resolves to the
   * assigned trip id ("" when the server did not echo one).
   */
  private async accept(offerId: string, token: string | null): Promise<void> {
    const commandId = this.getCommandId(offerId);
    const op = new RetryableOperation({
      maxRetries: this.assignMaxRetries,
      baseDelayMs: this.assignBaseDelayMs,
    });
    try {
      const tripId = await op.execute(async () => {
        const res = await apiFetch(`${getApiBaseURL()}/api/v1/drivers/me/commands`, {
          method: 'POST',
          headers: {
            Accept: 'application/json',
            'Content-Type': 'application/json',
            ...(token ? { Authorization: `Bearer ${token}` } : {}),
          },
          body: JSON.stringify({
            command_id: commandId,
            type: 'ACCEPT_OFFER',
            payload: { offer_id: offerId },
          }),
        });
        // 409/422 = offer already taken, expired or answered: terminal.
        if (res.status === 409 || res.status === 422) return null;
        if (!res.ok) throw new Error(`Accept failed: HTTP ${res.status}`);
        const body = (await res.json().catch(() => null)) as
          | { success?: boolean; trip_id?: string }
          | null;
        if (body && body.success === false) return null;
        return body && typeof body.trip_id === 'string' ? body.trip_id : '';
      });
      if (tripId === null) return;
      // Notify once per accepted offer even if later polls re-send it
      if (!this.acceptedOfferIds.has(offerId)) {
        this.acceptedOfferIds.add(offerId);
        this.acceptedCount += 1;
        const subject = tripId || offerId;
        this.emitAccepted({ tripId: subject });
        NotificationService.showDispatchNotification(
          subject,
          'Avandab Logistics Hub',
          'Assigned Consignee Route',
        ).catch(() => {});
      }
      console.log(`[TRIP POLLER SUCCESS] Offer ${offerId} accepted`);
    } catch (err) {
      console.warn(
        `[TRIP POLLER] Auto-accept failed for ${offerId}:`,
        err instanceof Error ? err.message : err,
      );
    }
  }
}

export const TripPoller = new TripPollerService();
