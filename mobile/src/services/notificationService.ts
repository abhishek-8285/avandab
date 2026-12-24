import * as Notifications from 'expo-notifications';
import Constants from 'expo-constants';
import { Colors } from '../constants/theme';
import { Platform } from 'react-native';
import { VoiceAnnouncement } from './voiceAnnouncement';
import { getApiBaseURL } from '../constants/network';
import { apiFetch } from './apiClient';
import { useAuthStore } from '../stores/authStore';
import { notify } from '../stores/noticeStore';

// Configure foreground notification behavior (alert, sound, badge)
Notifications.setNotificationHandler({
  handleNotification: async () => ({
    shouldShowAlert: true,
    shouldPlaySound: true,
    shouldSetBadge: true,
    shouldShowBanner: true,
    shouldShowList: true,
    priority: Notifications.AndroidNotificationPriority.MAX,
  }),
});

export interface DispatchNotificationPayload {
  tripNumber: string;
  origin: string;
  destination: string;
  advanceAmount?: number;
  tripId?: string;
}

class MobileNotificationService {
  private initialized = false;
  private initPromise: Promise<boolean> | null = null;
  private responseListenerSub: Notifications.Subscription | null = null;
  private pushTokenSub: Notifications.Subscription | null = null;
  private onAcceptDispatchCallback: ((tripId: string) => void) | null = null;
  private pendingTripId: string | null = null;
  private handledResponseIds = new Set<string>();
  private lastRegisteredPushToken: string | null = null;

  setOnAcceptDispatch(cb: (tripId: string) => void) {
    this.onAcceptDispatchCallback = cb;
    // A tap that cold-started the app arrived before the UI registered.
    if (this.pendingTripId) {
      const tripId = this.pendingTripId;
      this.pendingTripId = null;
      cb(tripId);
    }
  }

  private handleNotificationResponse(response: Notifications.NotificationResponse) {
    const requestId = response.notification.request.identifier;
    if (this.handledResponseIds.has(requestId)) return;
    this.handledResponseIds.add(requestId);

    const actionId = response.actionIdentifier;
    const data = response.notification.request.content.data as any;

    if (actionId === 'ACCEPT_LOAD' || actionId === Notifications.DEFAULT_ACTION_IDENTIFIER) {
      // Server FCM payloads use snake_case; local ones use tripId/tripNumber.
      const targetTripId = data?.tripId || data?.tripNumber || data?.trip_id || data?.trip_number;
      if (!targetTripId) return;
      if (this.onAcceptDispatchCallback) this.onAcceptDispatchCallback(targetTripId);
      else this.pendingTripId = targetTripId;
    } else if (actionId === 'CALL_HUB') {
      // No dispatcher number exists on record — never dial a hardcoded
      // one from a notification action.
      notify({ title: 'Call Hub', message: 'Dispatcher contact is not available for this trip.', tone: 'warning' });
    }
  }

  async init(): Promise<boolean> {
    if (this.initialized) return true;
    if (this.initPromise) return this.initPromise;
    this.initPromise = this.initialize().finally(() => {
      this.initPromise = null;
    });
    return this.initPromise;
  }

  private async initialize(): Promise<boolean> {
    try {
      if (Platform.OS === 'android') {
        // High-priority channel for load dispatches
        await Notifications.setNotificationChannelAsync('dispatches', {
          name: 'Trip & Dispatch Alerts',
          importance: Notifications.AndroidImportance.MAX,
          vibrationPattern: [0, 250, 250, 250],
          lightColor: Colors.primary,
          enableLights: true,
          enableVibrate: true,
          showBadge: true,
          lockscreenVisibility: Notifications.AndroidNotificationVisibility.PUBLIC,
        });

        // Emergency / SOS channel
        await Notifications.setNotificationChannelAsync('emergency', {
          name: 'Emergency & Safety Alerts',
          importance: Notifications.AndroidImportance.MAX,
          vibrationPattern: [0, 500, 250, 500, 250, 500],
          lightColor: Colors.danger,
          enableLights: true,
          enableVibrate: true,
          showBadge: true,
          lockscreenVisibility: Notifications.AndroidNotificationVisibility.PUBLIC,
        });

        // General notifications channel
        await Notifications.setNotificationChannelAsync('general', {
          name: 'General Updates & Compliance',
          importance: Notifications.AndroidImportance.HIGH,
          vibrationPattern: [0, 200],
          lightColor: Colors.accent,
        });
      }

      // Configure category with actionable buttons for the notification bar
      await Notifications.setNotificationCategoryAsync('dispatch_actions', [
        {
          identifier: 'ACCEPT_LOAD',
          buttonTitle: 'ACCEPT LOAD',
          options: { opensAppToForeground: true },
        },
        {
          identifier: 'CALL_HUB',
          buttonTitle: 'CALL HUB',
          options: { opensAppToForeground: false },
        },
      ]);

      // Listen for notification action taps from the system notification bar
      if (!this.responseListenerSub) {
        this.responseListenerSub = Notifications.addNotificationResponseReceivedListener((response) => {
          this.handleNotificationResponse(response);
        });
        // Cold start: the tap that launched the app is not delivered to the
        // listener above, so consume the last response too (deduped by id).
        const lastResponse = await Notifications.getLastNotificationResponseAsync?.();
        if (lastResponse) this.handleNotificationResponse(lastResponse);
      }

      // A rolled device push token invalidates the old one; re-register it.
      // Android registers the token handed to the listener directly:
      // calling getDevicePushTokenAsync() here would re-emit this event in a loop.
      if (!this.pushTokenSub && typeof Notifications.addPushTokenListener === 'function') {
        this.pushTokenSub = Notifications.addPushTokenListener((tokenData) => {
          if (Platform.OS === 'android' && tokenData?.data) {
            this.registerPushToken(tokenData.data).catch(() => {});
            return;
          }
          this.syncPushToken().catch(() => {});
        });
      }

      const { status: existingStatus } = await Notifications.getPermissionsAsync();
      let finalStatus = existingStatus;
      if (existingStatus !== 'granted') {
        const { status } = await Notifications.requestPermissionsAsync();
        finalStatus = status;
      }

      this.initialized = true;
      console.log('[NOTIFICATION SERVICE] Initialized with actionable categories');
      if (finalStatus === 'granted') {
        this.syncPushToken().catch(() => {});
      }
      return finalStatus === 'granted';
    } catch (e: any) {
      console.log('[NOTIFICATION INIT WARNING]', e?.message);
      return false;
    }
  }

  async syncPushToken(): Promise<void> {
    try {
      const token = useAuthStore.getState().token;
      if (!token) return;

      // Android talks to the backend's FCM v1 sender directly, so it needs the
      // native FCM token. iOS has no direct FCM path in the backend yet, so it
      // keeps the Expo token (which needs the EAS project id).
      let pushToken: string | undefined;
      if (Platform.OS === 'android') {
        const nativeToken = await Notifications.getDevicePushTokenAsync().catch(() => null);
        pushToken = nativeToken?.data;
        if (!pushToken) {
          console.log('[PUSH TOKEN SYNC] FCM device token unavailable (check google-services.json)');
          return;
        }
      } else {
        const projectId = (Constants.expoConfig?.extra as any)?.eas?.projectId as string | undefined;
        if (!projectId) {
          console.log('[PUSH TOKEN SYNC] No EAS projectId configured; skipping registration');
          return;
        }
        const pushTokenData = await Notifications.getExpoPushTokenAsync({ projectId }).catch(() => null);
        pushToken = pushTokenData?.data;
        if (!pushToken) return;
      }

      await this.registerPushToken(pushToken);
    } catch (e: any) {
      console.log('[PUSH TOKEN SYNC WARNING]', e?.message);
    }
  }

  private async registerPushToken(pushToken: string): Promise<void> {
    const token = useAuthStore.getState().token;
    if (!token || !pushToken) return;

    const modelName = (Platform.constants as any)?.Model || (Platform.constants as any)?.Brand || 'unknown';
    const deviceId = `${Platform.OS}-${modelName}`;
    const key = `${deviceId}:${pushToken}`;
    // The push-token listener fires on every native token read; skip repeats.
    if (key === this.lastRegisteredPushToken) return;
    this.lastRegisteredPushToken = key;

    try {
      await apiFetch(`${getApiBaseURL()}/api/v1/drivers/me/push-token`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          Authorization: `Bearer ${token}`,
        },
        body: JSON.stringify({
          device_id: deviceId,
          push_token: pushToken,
          platform: Platform.OS,
        }),
      });
      console.log('[PUSH TOKEN REGISTERED]');
    } catch (e) {
      this.lastRegisteredPushToken = null;
      throw e;
    }
  }

  // Trigger instant local notification in system notification bar + vernacular voice
  async showDispatchNotification(payload: DispatchNotificationPayload | string, origin?: string, destination?: string): Promise<void> {
    try {
      await this.init();

      const tripNumber = typeof payload === 'string' ? payload : payload.tripNumber;
      const tripOrigin = typeof payload === 'string' ? (origin || 'Fleet Hub') : payload.origin;
      const tripDest = typeof payload === 'string' ? (destination || 'Delivery Location') : payload.destination;
      const tripId = typeof payload === 'object' ? (payload.tripId || tripNumber) : tripNumber;
      const advance = typeof payload === 'object' ? payload.advanceAmount : undefined;

      // 1. Android Notification Bar Heads-Up Banner with Action Buttons
      await Notifications.scheduleNotificationAsync({
        content: {
          title: `🚚 New Trip Assigned: #${tripNumber}`,
          body: `Route: ${tripOrigin} ➔ ${tripDest}${advance ? `\nAdvance: ₹${advance.toLocaleString('en-IN')}` : ''}`,
          data: { tripNumber, tripId, origin: tripOrigin, destination: tripDest, type: 'dispatch' },
          categoryIdentifier: 'dispatch_actions',
          sound: 'default',
          badge: 1,
        },
        trigger: {
          channelId: 'dispatches',
          seconds: 1,
        } as any,
      });

      // 2. Vernacular Voice Prompt
      await VoiceAnnouncement.announceDispatch({
        tripNumber,
        origin: tripOrigin,
        destination: tripDest,
        advanceAmount: advance,
      });
    } catch (e: any) {
      console.log('[NOTIFICATION DISPATCH ERROR]', e?.message);
    }
  }

  async showSOSAlert(tripNumber?: string): Promise<void> {
    try {
      await this.init();
      await Notifications.scheduleNotificationAsync({
        content: {
          title: '🚨 Emergency SOS Dispatched',
          body: `Panic alert broadcasted with GPS coordinates to Avandab Fleet Response Team.`,
          data: { tripNumber, type: 'sos' },
          sound: 'default',
          priority: Notifications.AndroidNotificationPriority.MAX,
        },
        trigger: {
          channelId: 'emergency',
          seconds: 1,
        } as any,
      });

      await VoiceAnnouncement.announceSOS();
    } catch (e: any) {
      console.log('[NOTIFICATION SOS ERROR]', e?.message);
    }
  }

  async showGeneralAlert(title: string, body: string, data?: Record<string, any>): Promise<void> {
    try {
      await this.init();
      await Notifications.scheduleNotificationAsync({
        content: {
          title,
          body,
          data: data || {},
          sound: 'default',
        },
        trigger: {
          channelId: 'general',
        } as any,
      });
    } catch (e: any) {
      console.log('[NOTIFICATION GENERAL ERROR]', e?.message);
    }
  }
}

export const NotificationService = new MobileNotificationService();
