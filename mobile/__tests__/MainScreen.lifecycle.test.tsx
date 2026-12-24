import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react-native';
import { MainScreen } from '../src/features/shell/screens/MainScreen';
import { Telemetry } from '../src/services/telemetry';
import { MQTT } from '../src/services/mqtt';
import { SyncEngine } from '../src/services/syncEngine';
import { TripPoller } from '../src/services/tripPoller';
import { NotificationService } from '../src/services/notificationService';
import { useAuthStore } from '../src/stores/authStore';
import { useLanguageStore } from '../src/stores/languageStore';
import { notify } from '../src/stores/noticeStore';
import { t } from '../src/i18n';

const mockTripsTabRender = jest.fn();

jest.mock('@react-navigation/native', () => ({
  useNavigation: () => ({ navigate: jest.fn() }),
  useFocusEffect: jest.fn(),
}));

jest.mock('@tanstack/react-query', () => ({
  useQuery: jest.fn(() => ({ data: [], isLoading: false })),
}));

jest.mock('../src/features/shell/queryClient', () => ({
  queryClient: { invalidateQueries: jest.fn().mockResolvedValue(undefined) },
}));

jest.mock('../src/features/shell/components/AppHeader', () => ({ AppHeader: () => null }));
jest.mock('../src/features/shell/components/TripsTab', () => ({
  TripsTab: (props: unknown) => {
    mockTripsTabRender(props);
    return null;
  },
}));
jest.mock('../src/features/shell/components/DispatchTab', () => ({ DispatchTab: () => null }));
jest.mock('../src/features/shell/components/QuickScanSheet', () => ({ QuickScanSheet: () => null }));
jest.mock('../src/components/PaisaScreen', () => ({ PaisaScreen: () => null }));
jest.mock('../src/components/ComplianceBanner', () => ({ ComplianceBanner: () => null }));
jest.mock('../src/components/VoiceKharchaSheet', () => ({ VoiceKharchaSheet: () => null }));
jest.mock('../src/features/dispatch/hooks/useDispatchOffers', () => ({
  useDispatchOffers: () => ({
    offers: [],
    loading: false,
    acceptOffer: jest.fn(),
    rejectOffer: jest.fn(),
  }),
}));
jest.mock('../src/services/analytics', () => ({
  Analytics: { init: jest.fn(), identify: jest.fn(), track: jest.fn() },
}));
jest.mock('../src/services/telemetry', () => ({
  Telemetry: {
    requestLocationPermission: jest.fn(),
    startLiveLocationTracking: jest.fn(),
    stopLiveLocationTracking: jest.fn(),
  },
  canPublishFix: jest.fn(() => false),
}));
jest.mock('../src/services/mqtt', () => ({
  MQTT: {
    connect: jest.fn(),
    onDispatch: jest.fn(() => jest.fn()),
    publishLocation: jest.fn(),
  },
}));
jest.mock('../src/services/syncEngine', () => ({
  SyncEngine: {
    startAutoSync: jest.fn(),
    stopAutoSync: jest.fn(),
    flushOfflineQueues: jest.fn().mockResolvedValue(undefined),
  },
}));
jest.mock('../src/services/tripPoller', () => ({
  TripPoller: {
    start: jest.fn(),
    stop: jest.fn(),
    onTripAccepted: jest.fn(() => jest.fn()),
  },
}));
jest.mock('../src/services/notificationService', () => ({
  NotificationService: { setOnAcceptDispatch: jest.fn() },
}));
jest.mock('../src/stores/authStore', () => ({ useAuthStore: jest.fn() }));
jest.mock('../src/stores/noticeStore', () => ({ notify: jest.fn() }));

const mockedAuth = useAuthStore as unknown as jest.Mock;
const telemetry = Telemetry as unknown as {
  requestLocationPermission: jest.Mock;
  startLiveLocationTracking: jest.Mock;
  stopLiveLocationTracking: jest.Mock;
};
const mqtt = MQTT as unknown as { connect: jest.Mock };
const sync = SyncEngine as unknown as {
  startAutoSync: jest.Mock;
  stopAutoSync: jest.Mock;
  flushOfflineQueues: jest.Mock;
};
const poller = TripPoller as unknown as { start: jest.Mock; stop: jest.Mock };
const notifications = NotificationService as unknown as { setOnAcceptDispatch: jest.Mock };
const mockNotify = notify as jest.Mock;

describe('MainScreen lifecycle', () => {
  beforeEach(() => {
    useLanguageStore.setState({ locale: 'en' });
    mockedAuth.mockReturnValue({ token: 'tok', user: { id: 'u1', driverId: 'd1' } });
    telemetry.requestLocationPermission.mockResolvedValue({
      granted: true,
      latitude: 19.076,
      longitude: 72.8777,
      error: null,
    });
    telemetry.startLiveLocationTracking.mockReset();
    telemetry.stopLiveLocationTracking.mockReset();
    mockTripsTabRender.mockClear();
  });

  test('GPS fixes do not re-render and tab switches keep one watcher alive', async () => {
    render(<MainScreen />);
    await waitFor(() => expect(telemetry.startLiveLocationTracking).toHaveBeenCalledTimes(1));

    const renders = mockTripsTabRender.mock.calls.length;
    const onLiveFix = telemetry.startLiveLocationTracking.mock.calls[0][0];
    act(() => onLiveFix(19.08, 72.88));
    expect(mockTripsTabRender).toHaveBeenCalledTimes(renders);

    fireEvent.press(screen.getByText('DISPATCH'));

    expect(telemetry.stopLiveLocationTracking).not.toHaveBeenCalled();
    expect(telemetry.requestLocationPermission).toHaveBeenCalledTimes(1);
    expect(telemetry.startLiveLocationTracking).toHaveBeenCalledTimes(1);
  });

  test('locale change re-renders labels without restarting session services', async () => {
    render(<MainScreen />);
    await waitFor(() => expect(mqtt.connect).toHaveBeenCalledTimes(1));

    act(() => useLanguageStore.setState({ locale: 'hi' }));

    expect(screen.getByText('बुकिंग')).toBeTruthy();
    expect(mqtt.connect).toHaveBeenCalledTimes(1);
    expect(sync.startAutoSync).toHaveBeenCalledTimes(1);
    expect(poller.start).toHaveBeenCalledTimes(1);

    const onAccept = notifications.setOnAcceptDispatch.mock.calls.at(-1)?.[0];
    act(() => onAccept('trip-1'));
    expect(mockNotify).toHaveBeenCalledWith(
      expect.objectContaining({ title: t('dispatch.accepted', 'Trip Accepted', 'hi') })
    );
  });
});
