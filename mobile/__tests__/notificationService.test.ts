import { NotificationService } from '../src/services/notificationService';

const lastResponse = {
  actionIdentifier: 'ACCEPT_LOAD',
  notification: {
    request: {
      identifier: 'notif-1',
      content: { data: { tripId: 'trip-9' } },
    },
  },
};

jest.mock('expo-notifications', () => ({
  setNotificationHandler: jest.fn(),
  DEFAULT_ACTION_IDENTIFIER: 'expo.modules.notifications.actions.DEFAULT',
  AndroidNotificationPriority: { MAX: 'max' },
  AndroidImportance: { MAX: 5, HIGH: 4 },
  AndroidNotificationVisibility: { PUBLIC: 1 },
  setNotificationChannelAsync: jest.fn(),
  setNotificationCategoryAsync: jest.fn(),
  addNotificationResponseReceivedListener: jest.fn(() => ({ remove: jest.fn() })),
  getLastNotificationResponseAsync: jest.fn().mockResolvedValue({
    actionIdentifier: 'ACCEPT_LOAD',
    notification: { request: { identifier: 'notif-1', content: { data: { tripId: 'trip-9' } } } },
  }),
  getPermissionsAsync: jest.fn().mockResolvedValue({ status: 'granted' }),
  requestPermissionsAsync: jest.fn().mockResolvedValue({ status: 'granted' }),
  getExpoPushTokenAsync: jest.fn(),
  getDevicePushTokenAsync: jest.fn().mockResolvedValue({ type: 'android', data: 'fcm-token-123' }),
  scheduleNotificationAsync: jest.fn(),
}));

// The tap listener is registered once during init; setup.ts clears mock calls
// before every test, so capture the callback before that happens.
let tapListener: (response: typeof lastResponse) => void;

beforeAll(async () => {
  await NotificationService.init();
  // eslint-disable-next-line @typescript-eslint/no-require-imports -- reading the mocked module instance
  const notifications = require('expo-notifications');
  tapListener = notifications.addNotificationResponseReceivedListener.mock.calls[0][0];
});

describe('NotificationService notification taps', () => {
  it('delivers a tap that launched the app once the trip callback registers', () => {
    const onAcceptDispatch = jest.fn();
    NotificationService.setOnAcceptDispatch(onAcceptDispatch);

    expect(onAcceptDispatch).toHaveBeenCalledWith('trip-9');
    expect(onAcceptDispatch).toHaveBeenCalledTimes(1);
  });

  it('does not deliver the same notification response twice', () => {
    const onAcceptDispatch = jest.fn();
    NotificationService.setOnAcceptDispatch(onAcceptDispatch);

    tapListener(lastResponse);

    expect(onAcceptDispatch).not.toHaveBeenCalled();
  });
});
