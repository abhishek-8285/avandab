// Coverage strengthening for MobileNotificationService (was ~35% stmts):
// foreground handler config, android channels, permission outcomes, tap
// routing (accept / default / call-hub / dedupe / pending), push-token sync
// branches, and every show* helper (success + swallowed native failure).
import { Platform } from 'react-native';
import Constants from 'expo-constants';
import * as Speech from 'expo-speech';
import { NotificationService } from '../src/services/notificationService';
import { useAuthStore } from '../src/stores/authStore';
import { useNoticeStore } from '../src/stores/noticeStore';

jest.mock('expo-notifications', () => ({
  setNotificationHandler: jest.fn(),
  DEFAULT_ACTION_IDENTIFIER: 'expo.modules.notifications.actions.DEFAULT',
  AndroidNotificationPriority: { MAX: 'max' },
  AndroidImportance: { MAX: 5, HIGH: 4 },
  AndroidNotificationVisibility: { PUBLIC: 1 },
  setNotificationChannelAsync: jest.fn().mockResolvedValue(undefined),
  setNotificationCategoryAsync: jest.fn().mockResolvedValue(undefined),
  addNotificationResponseReceivedListener: jest.fn(() => ({ remove: jest.fn() })),
  getLastNotificationResponseAsync: jest.fn().mockResolvedValue(null),
  getPermissionsAsync: jest.fn().mockResolvedValue({ status: 'granted' }),
  requestPermissionsAsync: jest.fn().mockResolvedValue({ status: 'granted' }),
  getExpoPushTokenAsync: jest.fn().mockResolvedValue({ data: 'ExponentPushToken[x]' }),
  getDevicePushTokenAsync: jest.fn().mockResolvedValue({ type: 'android', data: 'fcm-token-123' }),
  scheduleNotificationAsync: jest.fn().mockResolvedValue('notif-id'),
}));

jest.mock('expo-constants', () => ({
  __esModule: true,
  default: { expoConfig: { extra: { eas: { projectId: 'proj-1' } } } },
}));

jest.mock('expo-speech', () => ({
  stop: jest.fn().mockResolvedValue(undefined),
  speak: jest.fn(),
}));

const notifications = jest.requireMock('expo-notifications') as any;
const constants = Constants as any;
const speech = Speech as unknown as { speak: jest.Mock; stop: jest.Mock };
const svc = NotificationService as any;
const originalOS = Platform.OS;
const foregroundHandler = notifications.setNotificationHandler.mock.calls[0][0].handleNotification;

const response = (id: string, actionIdentifier: string, data: Record<string, any> = {}) => ({
  actionIdentifier,
  notification: { request: { identifier: id, content: { data } } },
});

const tapListener = () => notifications.addNotificationResponseReceivedListener.mock.calls[0][0];
const lastScheduled = () =>
  notifications.scheduleNotificationAsync.mock.calls[notifications.scheduleNotificationAsync.mock.calls.length - 1][0];

describe('NotificationService coverage', () => {
  beforeEach(() => {
    (Platform as any).OS = 'ios';
    svc.initialized = false;
    svc.responseListenerSub = null;
    svc.onAcceptDispatchCallback = null;
    svc.pendingTripId = null;
    svc.handledResponseIds = new Set();
    svc.lastRegisteredPushToken = null;
    useAuthStore.setState({ token: null });
    constants.expoConfig.extra.eas.projectId = 'proj-1';
    notifications.setNotificationChannelAsync.mockResolvedValue(undefined);
    notifications.setNotificationCategoryAsync.mockResolvedValue(undefined);
    notifications.addNotificationResponseReceivedListener.mockImplementation(() => ({ remove: jest.fn() }));
    notifications.getLastNotificationResponseAsync.mockResolvedValue(null);
    notifications.getPermissionsAsync.mockResolvedValue({ status: 'granted' });
    notifications.requestPermissionsAsync.mockResolvedValue({ status: 'granted' });
    notifications.getExpoPushTokenAsync.mockResolvedValue({ data: 'ExponentPushToken[x]' });
    notifications.scheduleNotificationAsync.mockResolvedValue('notif-id');
    global.fetch = jest.fn().mockResolvedValue({ ok: true }) as any;
  });

  afterEach(() => {
    (Platform as any).OS = originalOS;
  });

  test('foreground handler requests alert, sound, badge, banner and list', async () => {
    await expect(foregroundHandler()).resolves.toMatchObject({
      shouldShowAlert: true,
      shouldPlaySound: true,
      shouldSetBadge: true,
      shouldShowBanner: true,
      shouldShowList: true,
      priority: 'max',
    });
  });

  test('init is idempotent and only registers categories once', async () => {
    await expect(svc.init()).resolves.toBe(true);
    await expect(svc.init()).resolves.toBe(true);

    expect(notifications.setNotificationCategoryAsync).toHaveBeenCalledTimes(1);
    expect(notifications.setNotificationCategoryAsync).toHaveBeenCalledWith('dispatch_actions', [
      expect.objectContaining({ identifier: 'ACCEPT_LOAD', buttonTitle: 'ACCEPT LOAD' }),
      expect.objectContaining({ identifier: 'CALL_HUB', buttonTitle: 'CALL HUB' }),
    ]);
  });

  test('android init creates the dispatch, emergency and general channels', async () => {
    (Platform as any).OS = 'android';

    await expect(svc.init()).resolves.toBe(true);

    expect(notifications.setNotificationChannelAsync).toHaveBeenCalledTimes(3);
    expect(notifications.setNotificationChannelAsync).toHaveBeenCalledWith(
      'dispatches',
      expect.objectContaining({ name: 'Trip & Dispatch Alerts', importance: 5, showBadge: true })
    );
    expect(notifications.setNotificationChannelAsync).toHaveBeenCalledWith(
      'emergency',
      expect.objectContaining({ name: 'Emergency & Safety Alerts', importance: 5 })
    );
    expect(notifications.setNotificationChannelAsync).toHaveBeenCalledWith(
      'general',
      expect.objectContaining({ name: 'General Updates & Compliance', importance: 4 })
    );
  });

  test('ios init does not touch notification channels', async () => {
    await svc.init();

    expect(notifications.setNotificationChannelAsync).not.toHaveBeenCalled();
  });

  test('denied permission requests access and reports not granted without syncing', async () => {
    notifications.getPermissionsAsync.mockResolvedValue({ status: 'denied' });
    notifications.requestPermissionsAsync.mockResolvedValue({ status: 'denied' });
    const sync = jest.spyOn(svc, 'syncPushToken');

    await expect(svc.init()).resolves.toBe(false);

    expect(notifications.requestPermissionsAsync).toHaveBeenCalledTimes(1);
    expect(sync).not.toHaveBeenCalled();
  });

  test('already-granted permission skips the prompt and syncs the push token', async () => {
    const sync = jest.spyOn(svc, 'syncPushToken').mockResolvedValue(undefined);

    await expect(svc.init()).resolves.toBe(true);

    expect(notifications.requestPermissionsAsync).not.toHaveBeenCalled();
    expect(sync).toHaveBeenCalledTimes(1);
  });

  test('a native setup failure returns false and leaves the service uninitialized', async () => {
    notifications.setNotificationCategoryAsync.mockRejectedValueOnce(new Error('native boom'));

    await expect(svc.init()).resolves.toBe(false);

    expect(svc.initialized).toBe(false);
  });

  test('does not register a second tap listener when one already exists', async () => {
    await svc.init();
    svc.initialized = false;
    await svc.init();

    expect(notifications.addNotificationResponseReceivedListener).toHaveBeenCalledTimes(1);
    expect(notifications.getLastNotificationResponseAsync).toHaveBeenCalledTimes(1);
  });

  test('a cold-start tap is held until the dispatch callback registers', async () => {
    notifications.getLastNotificationResponseAsync.mockResolvedValue(
      response('cold-1', 'ACCEPT_LOAD', { tripId: 'trip-cold' })
    );

    await svc.init();
    expect(svc.pendingTripId).toBe('trip-cold');

    const onAccept = jest.fn();
    svc.setOnAcceptDispatch(onAccept);

    expect(onAccept).toHaveBeenCalledWith('trip-cold');
    expect(svc.pendingTripId).toBeNull();
  });

  test('tap routing: accept, default action fallback, dedupe, and missing target', async () => {
    await svc.init();
    const tap = tapListener();
    const onAccept = jest.fn();
    svc.setOnAcceptDispatch(onAccept);

    tap(response('n1', 'ACCEPT_LOAD', { tripId: 'trip-1' }));
    expect(onAccept).toHaveBeenLastCalledWith('trip-1');

    tap(response('n1', 'ACCEPT_LOAD', { tripId: 'trip-1' })); // duplicate id
    expect(onAccept).toHaveBeenCalledTimes(1);

    tap(response('n2', notifications.DEFAULT_ACTION_IDENTIFIER, { tripNumber: 'TRP-42' }));
    expect(onAccept).toHaveBeenLastCalledWith('TRP-42');

    // Server FCM payloads carry snake_case keys.
    tap(response('n2b', notifications.DEFAULT_ACTION_IDENTIFIER, { trip_id: 'trip-fcm' }));
    expect(onAccept).toHaveBeenLastCalledWith('trip-fcm');

    tap(response('n3', 'ACCEPT_LOAD', {}));
    expect(onAccept).toHaveBeenCalledTimes(3);
  });

  test('a tap with no registered callback is parked and delivered later', async () => {
    await svc.init();
    const tap = tapListener();

    tap(response('n4', 'ACCEPT_LOAD', { tripId: 'trip-4' }));
    expect(svc.pendingTripId).toBe('trip-4');

    const onAccept = jest.fn();
    svc.setOnAcceptDispatch(onAccept);
    expect(onAccept).toHaveBeenCalledWith('trip-4');
  });

  test('CALL_HUB never dials a hardcoded number, it explains none is on record', async () => {
    useNoticeStore.setState({ notices: [], confirms: [] });
    await svc.init();

    tapListener()(response('n5', 'CALL_HUB'));

    expect(useNoticeStore.getState().notices.map((n) => n.title)).toContain('Call Hub');

    tapListener()(response('n6', 'SOME_OTHER_ACTION'));
    expect(useNoticeStore.getState().notices).toHaveLength(1);
  });

  test('push token sync does nothing without an auth token', async () => {
    useAuthStore.setState({ token: null });

    await svc.syncPushToken();

    expect(notifications.getExpoPushTokenAsync).not.toHaveBeenCalled();
    expect(global.fetch).not.toHaveBeenCalled();
  });

  test('android registers the native FCM device token without needing an EAS project id', async () => {
    (Platform as any).OS = 'android';
    useAuthStore.setState({ token: 'tok' });
    constants.expoConfig.extra.eas.projectId = undefined;

    await svc.syncPushToken();

    expect(notifications.getExpoPushTokenAsync).not.toHaveBeenCalled();
    const [url, opts] = (global.fetch as jest.Mock).mock.calls[0];
    expect(url).toBe('https://avandab.com/api/v1/drivers/me/push-token');
    expect(JSON.parse(opts.body)).toEqual({
      device_id: expect.stringMatching(/^android-/),
      push_token: 'fcm-token-123',
      platform: 'android',
    });
  });

  test('android skips registration when the native FCM token is unavailable', async () => {
    (Platform as any).OS = 'android';
    useAuthStore.setState({ token: 'tok' });
    notifications.getDevicePushTokenAsync.mockRejectedValueOnce(new Error('no firebase'));

    await svc.syncPushToken();

    expect(global.fetch).not.toHaveBeenCalled();
  });

  test('push token sync skips when no EAS project id is configured', async () => {
    useAuthStore.setState({ token: 'tok' });
    constants.expoConfig.extra.eas.projectId = undefined;

    await svc.syncPushToken();

    expect(notifications.getExpoPushTokenAsync).not.toHaveBeenCalled();
    expect(global.fetch).not.toHaveBeenCalled();
  });

  test('push token sync stops when the token request rejects', async () => {
    useAuthStore.setState({ token: 'tok' });
    notifications.getExpoPushTokenAsync.mockRejectedValueOnce(new Error('no token'));

    await expect(svc.syncPushToken()).resolves.toBeUndefined();

    expect(global.fetch).not.toHaveBeenCalled();
  });

  test('push token registration posts device id, token and platform', async () => {
    useAuthStore.setState({ token: 'tok' });

    await svc.syncPushToken();

    const [url, opts] = (global.fetch as jest.Mock).mock.calls[0];
    expect(url).toBe('https://avandab.com/api/v1/drivers/me/push-token');
    expect(opts.headers.Authorization).toBe('Bearer tok');
    expect(JSON.parse(opts.body)).toEqual({
      device_id: expect.stringMatching(/^ios-/),
      push_token: 'ExponentPushToken[x]',
      platform: 'ios',
    });
  });

  test('device id prefers Model, then Brand, then the unknown fallback', async () => {
    useAuthStore.setState({ token: 'tok' });
    let nativeConstants: any = { Model: 'Pixel 8' };
    jest.spyOn(Platform, 'constants', 'get').mockImplementation(() => nativeConstants);

    await svc.syncPushToken();
    nativeConstants = { Brand: 'OnePlus' };
    await svc.syncPushToken();
    nativeConstants = {};
    await svc.syncPushToken();

    const ids = (global.fetch as jest.Mock).mock.calls.map(([, opts]) => JSON.parse(opts.body).device_id);
    expect(ids).toEqual(['ios-Pixel 8', 'ios-OnePlus', 'ios-unknown']);
  });

  test('a failed push-token registration is swallowed', async () => {
    useAuthStore.setState({ token: 'tok' });
    (global.fetch as jest.Mock).mockRejectedValueOnce(new Error('network down'));

    await expect(svc.syncPushToken()).resolves.toBeUndefined();
  });

  test('dispatch notification (object) schedules an actionable heads-up and speaks', async () => {
    useAuthStore.setState({ token: null });

    await svc.showDispatchNotification({
      tripNumber: 'TRP-1',
      origin: 'Pune',
      destination: 'Mumbai',
      advanceAmount: 1500,
      tripId: 'trip-1',
    });

    const scheduled = lastScheduled();
    expect(scheduled.content.title).toBe('🚚 New Trip Assigned: #TRP-1');
    expect(scheduled.content.body).toContain('Route: Pune ➔ Mumbai');
    expect(scheduled.content.body).toContain('₹1,500');
    expect(scheduled.content.data).toEqual({
      tripNumber: 'TRP-1',
      tripId: 'trip-1',
      origin: 'Pune',
      destination: 'Mumbai',
      type: 'dispatch',
    });
    expect(scheduled.content.categoryIdentifier).toBe('dispatch_actions');
    expect(scheduled.trigger).toEqual({ channelId: 'dispatches', seconds: 1 });
    expect(speech.speak).toHaveBeenCalledWith(expect.stringContaining('Pune to Mumbai'), expect.any(Object));
  });

  test('dispatch notification never invents an advance amount', async () => {
    useAuthStore.setState({ token: null });

    await svc.showDispatchNotification({ tripNumber: 'TRP-2', origin: 'A', destination: 'B' });

    const scheduled = lastScheduled();
    expect(scheduled.content.data.tripId).toBe('TRP-2');
    // No advance was supplied: neither the banner nor the voice prompt may
    // display a number the backend never sent.
    expect(scheduled.content.body).not.toContain('₹');
    expect(speech.speak).toHaveBeenCalledWith(expect.not.stringContaining('₹'), expect.any(Object));
  });

  test('dispatch notification (string) uses hub defaults or explicit route', async () => {
    useAuthStore.setState({ token: null });

    await svc.showDispatchNotification('TRP-3');
    expect(lastScheduled().content.body).toContain('Route: Fleet Hub ➔ Delivery Location');

    await svc.showDispatchNotification('TRP-4', 'Delhi', 'Jaipur');
    const scheduled = lastScheduled();
    expect(scheduled.content.body).toContain('Route: Delhi ➔ Jaipur');
    expect(scheduled.content.data.tripId).toBe('TRP-4');
  });

  test('a scheduling failure in showDispatchNotification is swallowed', async () => {
    useAuthStore.setState({ token: null });
    notifications.scheduleNotificationAsync.mockRejectedValueOnce(new Error('no permission'));

    await expect(svc.showDispatchNotification('TRP-5')).resolves.toBeUndefined();

    expect(speech.speak).not.toHaveBeenCalled();
  });

  test('SOS alert uses the emergency channel and speaks the SOS prompt', async () => {
    useAuthStore.setState({ token: null });

    await svc.showSOSAlert('TRP-9');

    const scheduled = lastScheduled();
    expect(scheduled.content.title).toBe('🚨 Emergency SOS Dispatched');
    expect(scheduled.content.data).toEqual({ tripNumber: 'TRP-9', type: 'sos' });
    expect(scheduled.content.priority).toBe('max');
    expect(scheduled.trigger).toEqual({ channelId: 'emergency', seconds: 1 });
    expect(speech.speak).toHaveBeenCalledWith(expect.stringContaining('Emergency SOS sent'), expect.any(Object));
  });

  test('a scheduling failure in showSOSAlert is swallowed', async () => {
    useAuthStore.setState({ token: null });
    notifications.scheduleNotificationAsync.mockRejectedValueOnce(new Error('no permission'));

    await expect(svc.showSOSAlert()).resolves.toBeUndefined();
    expect(speech.speak).not.toHaveBeenCalled();
  });

  test('general alert forwards data and defaults it to {}', async () => {
    useAuthStore.setState({ token: null });

    await svc.showGeneralAlert('Heads up', 'Body text');
    expect(lastScheduled().content.data).toEqual({});
    expect(lastScheduled().trigger).toEqual({ channelId: 'general' });

    await svc.showGeneralAlert('Heads up', 'Body text', { tripId: 't1' });
    expect(lastScheduled().content.data).toEqual({ tripId: 't1' });
  });

  test('a scheduling failure in showGeneralAlert is swallowed', async () => {
    useAuthStore.setState({ token: null });
    notifications.scheduleNotificationAsync.mockRejectedValueOnce(new Error('no permission'));

    await expect(svc.showGeneralAlert('T', 'B')).resolves.toBeUndefined();
  });
});
