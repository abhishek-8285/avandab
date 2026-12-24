import React from 'react';
import { Linking } from 'react-native';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import { ActiveNavigationScreen } from '../src/components/ActiveNavigationScreen';
import { NoticeHost } from '../src/components/system/NoticeHost';
import { Telemetry } from '../src/services/telemetry';
import { commandQueue } from '../src/core/sync/commandQueue';
import { commandProcessor } from '../src/core/sync/commandProcessor';
import { OfflineQueue } from '../src/services/offlineQueue';
import { SyncEngine } from '../src/services/syncEngine';
import { useAuthStore } from '../src/stores/authStore';
import { useNoticeStore } from '../src/stores/noticeStore';
import type { Trip } from '../src/types/api';

jest.mock('../src/components/LiveDriverTrackingMap', () => ({
  LiveDriverTrackingMap: () => null,
}));

jest.mock('../src/services/telemetry', () => ({
  Telemetry: {
    startLiveLocationTracking: jest.fn(),
    stopLiveLocationTracking: jest.fn(),
  },
}));

jest.mock('../src/core/sync/commandQueue', () => ({
  commandQueue: { enqueueCommand: jest.fn() },
}));

jest.mock('../src/core/sync/commandProcessor', () => ({
  commandProcessor: { flush: jest.fn() },
}));

jest.mock('../src/services/offlineQueue', () => ({
  OfflineQueue: { enqueueExpense: jest.fn() },
}));

jest.mock('../src/services/syncEngine', () => ({
  SyncEngine: { flushOfflineQueues: jest.fn() },
}));

const baseTrip: Trip = {
  id: 'trip-1',
  tripNumber: 'TRP-1001',
  driverName: 'Rajesh Kumar',
  vehiclePlate: 'MH12AB1234',
  origin: 'Pune',
  destination: 'Mumbai',
  status: 'PENDING',
  startTime: '2026-12-23T09:00:00Z',
};

type ScreenProps = React.ComponentProps<typeof ActiveNavigationScreen>;

const originalFetch = global.fetch;
let fetchMock: jest.Mock;

function renderScreen(overrides: Partial<ScreenProps> = {}) {
  const onArriveAtStop = jest.fn();
  const onOpenSupport = jest.fn();
  const onMenuToggle = jest.fn();
  const utils = render(
    <>
      <ActiveNavigationScreen
        tripId="trip-1"
        trip={baseTrip}
        onArriveAtStop={onArriveAtStop}
        onOpenSupport={onOpenSupport}
        onMenuToggle={onMenuToggle}
        {...overrides}
      />
      <NoticeHost />
    </>
  );
  return { ...utils, onArriveAtStop, onOpenSupport, onMenuToggle };
}

beforeEach(() => {
  fetchMock = jest.fn();
  global.fetch = fetchMock as unknown as typeof fetch;

  useAuthStore.setState({ token: 'test-token' });
  useNoticeStore.setState({ notices: [], confirms: [] });

  (Telemetry.startLiveLocationTracking as jest.Mock).mockResolvedValue(undefined);
  (Telemetry.stopLiveLocationTracking as jest.Mock).mockImplementation(() => {});
  (commandQueue.enqueueCommand as jest.Mock).mockResolvedValue({ commandId: 'cmd-1' });
  (commandProcessor.flush as jest.Mock).mockResolvedValue({ synced: 1, failed: 0 });
  (OfflineQueue.enqueueExpense as jest.Mock).mockResolvedValue(undefined);
  (SyncEngine.flushOfflineQueues as jest.Mock).mockResolvedValue(undefined);
});

afterAll(() => {
  global.fetch = originalFetch;
});

describe('ActiveNavigationScreen', () => {
  it('resumes at the pickup stage for a PENDING trip', () => {
    const { getByText } = renderScreen({ trip: { ...baseTrip, status: 'PENDING' } });

    expect(getByText('STEP 1: EN ROUTE TO LOADING')).toBeTruthy();
    expect(getByText('CONFIRM LOADED & START TRANSIT')).toBeTruthy();
  });

  it('resumes at the transit stage for an IN_TRANSIT trip', () => {
    const { getByText } = renderScreen({ trip: { ...baseTrip, status: 'IN_TRANSIT' } });

    expect(getByText('STEP 2: HIGHWAY TRANSIT')).toBeTruthy();
    expect(getByText('ARRIVED AT DESTINATION FACTORY')).toBeTruthy();
  });

  it('sends START_TRIP then IN_TRANSIT before advancing the stage', async () => {
    const { getByLabelText, getByText } = renderScreen();

    fireEvent.press(getByLabelText('CONFIRM LOADED & START TRANSIT'));
    fireEvent.press(getByText('Yes, Start Transit'));

    await waitFor(() => expect(getByText('STEP 2: HIGHWAY TRANSIT')).toBeTruthy());

    expect(commandQueue.enqueueCommand).toHaveBeenNthCalledWith(1, 'START_TRIP', {
      trip_id: 'trip-1',
    });
    expect(commandQueue.enqueueCommand).toHaveBeenNthCalledWith(2, 'IN_TRANSIT', {
      trip_id: 'trip-1',
    });
    expect(commandProcessor.flush).toHaveBeenCalledTimes(2);
    expect(commandProcessor.flush).toHaveBeenCalledWith('test-token');
  });

  it('does not advance or queue IN_TRANSIT when START_TRIP sync fails', async () => {
    (commandProcessor.flush as jest.Mock).mockResolvedValue({ synced: 0, failed: 1 });
    const { getByLabelText, getByText } = renderScreen();

    fireEvent.press(getByLabelText('CONFIRM LOADED & START TRANSIT'));
    fireEvent.press(getByText('Yes, Start Transit'));

    await waitFor(() => expect(getByText('Not synced')).toBeTruthy());

    expect(commandQueue.enqueueCommand).toHaveBeenCalledTimes(1);
    expect(commandQueue.enqueueCommand).toHaveBeenCalledWith('START_TRIP', { trip_id: 'trip-1' });
    expect(getByText('STEP 1: EN ROUTE TO LOADING')).toBeTruthy();
  });

  it('sends no trip command when the loading confirmation is cancelled', () => {
    const { getByLabelText, getByText } = renderScreen();

    fireEvent.press(getByLabelText('CONFIRM LOADED & START TRANSIT'));
    fireEvent.press(getByText('Cancel'));

    expect(commandQueue.enqueueCommand).not.toHaveBeenCalled();
  });

  it('sends ARRIVED_DELIVERY when arrival is confirmed', async () => {
    const { getByText } = renderScreen({ trip: { ...baseTrip, status: 'IN_TRANSIT' } });

    fireEvent.press(getByText('ARRIVED AT DESTINATION FACTORY'));
    fireEvent.press(getByText('Confirm Arrival'));

    await waitFor(() => expect(getByText('STEP 3: UNLOADING & e-POD')).toBeTruthy());

    expect(commandQueue.enqueueCommand).toHaveBeenCalledWith('ARRIVED_DELIVERY', {
      trip_id: 'trip-1',
    });
  });

  it('opens the e-POD flow from the destination step', () => {
    const { getByText, onArriveAtStop } = renderScreen({
      trip: { ...baseTrip, status: 'COMPLETED' },
    });

    fireEvent.press(getByText('COMPLETE e-POD SIGNATURE'));

    expect(onArriveAtStop).toHaveBeenCalledTimes(1);
  });

  it('enqueues an expense with the trip id and flushes the queue', async () => {
    // The saved-toast uses a bare 3s setTimeout; fake timers keep it from
    // holding the Jest process open after the test.
    jest.useFakeTimers();
    try {
      const { getByLabelText, getByText } = renderScreen();

      fireEvent.press(getByLabelText('Add highway expense'));
      fireEvent.changeText(getByLabelText('Expense amount in rupees'), '1500');
      fireEvent.press(getByText('SAVE EXPENSE'));

      await waitFor(() => {
        expect(OfflineQueue.enqueueExpense).toHaveBeenCalledWith(
          expect.objectContaining({
            trip_id: 'trip-1',
            expense_type: 'fuel',
            amount: 1500,
            idempotency_key: expect.stringMatching(/^nav-exp-/),
          })
        );
        expect(getByText('Expense saved to passbook!')).toBeTruthy();
      });
      expect(SyncEngine.flushOfflineQueues).toHaveBeenCalled();
    } finally {
      jest.useRealTimers();
    }
  });

  it('rejects an expense without an amount', () => {
    const { getByLabelText, getByText } = renderScreen();

    fireEvent.press(getByLabelText('Add highway expense'));
    fireEvent.press(getByText('SAVE EXPENSE'));

    expect(getByText('Missing Amount')).toBeTruthy();
    expect(OfflineQueue.enqueueExpense).not.toHaveBeenCalled();
  });

  it('shows an honest notice when the e-way bill is missing (404)', async () => {
    fetchMock.mockResolvedValue({ status: 404, ok: false, json: async () => ({}) });
    const { getByLabelText, getByText } = renderScreen();

    fireEvent.press(getByLabelText('View GST e-way bill'));

    await waitFor(() => expect(getByText('No E-Way Bill')).toBeTruthy());
    expect(getByText('No e-way bill is linked to this trip.')).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/trips/trip-1/ewaybill'),
      expect.objectContaining({ headers: { Authorization: 'Bearer test-token' } })
    );
  });

  it('opens support from the support pill', () => {
    const { getByLabelText, onOpenSupport } = renderScreen();

    fireEvent.press(getByLabelText('Open support'));

    expect(onOpenSupport).toHaveBeenCalledTimes(1);
  });

  it('renders the SOS button', () => {
    const { getByTestId, getByText } = renderScreen();

    expect(getByTestId('driver-sos-button')).toBeTruthy();
    expect(getByText('SOS')).toBeTruthy();
  });

  it('keeps step 2 locked until pickup is confirmed', () => {
    const { getByLabelText, getByText } = renderScreen();

    fireEvent.press(getByLabelText('Step 2: Transit'));

    expect(getByText('Step 2 Locked')).toBeTruthy();
    expect(getByText(/You must confirm loading and departure at Pune/)).toBeTruthy();
    expect(commandQueue.enqueueCommand).not.toHaveBeenCalled();
  });

  it('warns instead of opening maps when the trip has no address', () => {
    const openURL = jest.spyOn(Linking, 'openURL');
    const { getByText } = renderScreen({
      trip: { ...baseTrip, origin: '', destination: '' },
    });

    fireEvent.press(getByText('NAVIGATE TO PICKUP (MAPS)'));

    expect(getByText('Navigation unavailable')).toBeTruthy();
    expect(openURL).not.toHaveBeenCalled();
  });
});
