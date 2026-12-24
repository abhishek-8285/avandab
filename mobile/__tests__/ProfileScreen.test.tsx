import React from 'react';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import { ProfileScreen } from '../src/components/ProfileScreen';
import { useAuthStore } from '../src/stores/authStore';
import { useLanguageStore } from '../src/stores/languageStore';
import { useNoticeStore } from '../src/stores/noticeStore';
import { BackgroundGPS } from '../src/services/backgroundLocation';
import { VoiceAnnouncement } from '../src/services/voiceAnnouncement';

jest.mock('../src/services/backgroundLocation', () => ({
  BackgroundGPS: { isRunning: jest.fn() },
}));
jest.mock('../src/services/voiceAnnouncement', () => ({
  VoiceAnnouncement: { isEnabled: jest.fn(), setEnabled: jest.fn() },
}));
jest.mock('../src/services/notificationService', () => ({
  NotificationService: { showDispatchNotification: jest.fn() },
}));

const fetchMock = jest.fn();
const originalFetch = global.fetch;

function jsonRes(body: unknown, ok = true, status = 200) {
  return { ok, status, json: async () => body };
}

const profilePayload = {
  driver_id: 'DRV-77',
  name: 'Suresh Patil',
  phone: '9876543210',
  status: 'available',
  vehicle_plate: 'MH12AB1234',
};

function renderScreen(overrides: Partial<React.ComponentProps<typeof ProfileScreen>> = {}) {
  const props = {
    onBack: jest.fn(),
    onSignOut: jest.fn(),
    onOpenDocumentVault: jest.fn(),
    onOpenSupport: jest.fn(),
    onOpenIssues: jest.fn(),
    ...overrides,
  };
  return { ...render(<ProfileScreen {...props} />), props };
}

beforeEach(() => {
  jest.clearAllMocks();
  global.fetch = fetchMock as unknown as typeof fetch;
  fetchMock.mockResolvedValue(jsonRes(profilePayload));
  (BackgroundGPS.isRunning as jest.Mock).mockResolvedValue(true);
  (VoiceAnnouncement.isEnabled as jest.Mock).mockReturnValue(true);
  useAuthStore.setState({
    token: 'tok-1',
    user: { id: 'u1', name: 'Ravi Kumar', role: 'driver', email: 'ravi@example.com', driverId: 'drv-1' },
    isAuthenticated: true,
    isLoading: false,
    activeMode: 'driver',
  });
  useLanguageStore.setState({ locale: 'en' });
});

afterAll(() => {
  global.fetch = originalFetch;
});

describe('ProfileScreen', () => {
  it('loads the driver profile and renders the real values', async () => {
    const { getByText } = renderScreen();

    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());
    expect(getByText('9876543210')).toBeTruthy();
    expect(getByText('MH12AB1234')).toBeTruthy();
    expect(getByText('DRV-77')).toBeTruthy();
    expect(getByText('ACTIVE')).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/drivers/me'),
      expect.objectContaining({
        headers: expect.objectContaining({ Authorization: 'Bearer tok-1' }),
      })
    );
  });

  it('falls back to the signed-in user and honest dashes when the profile call fails', async () => {
    fetchMock.mockRejectedValue(new Error('offline'));
    (BackgroundGPS.isRunning as jest.Mock).mockResolvedValue(false);

    const { getByText, getAllByText } = renderScreen();

    await waitFor(() => expect(getByText('Ravi Kumar')).toBeTruthy());
    // Phone and vehicle are unknown offline: dashes, never invented values.
    expect(getAllByText('—').length).toBeGreaterThanOrEqual(2);
    expect(getByText('STANDBY')).toBeTruthy();
    expect(getByText('ON DUTY')).toBeTruthy();
  });

  it.each([
    ['leave', 'ON BREAK'],
    ['inactive', 'OFF DUTY'],
  ])('maps server duty status %s to the %s pill', async (status, pill) => {
    fetchMock.mockResolvedValue(jsonRes({ ...profilePayload, status }));

    const { getByText } = renderScreen();

    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());
    expect(getByText(pill)).toBeTruthy();
  });

  it('posts the chosen duty status and updates the pill', async () => {
    const { getByText, queryByText } = renderScreen();
    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());

    fireEvent.press(getByText('ON DUTY'));
    expect(getByText('Update Duty Status')).toBeTruthy();
    fireEvent.press(getByText('ON BREAK'));

    await waitFor(() => {
      const statusCall = fetchMock.mock.calls.find(([url]) => String(url).includes('/drivers/me/status'));
      expect(statusCall).toBeTruthy();
      expect(statusCall[1].method).toBe('POST');
      expect(JSON.parse(statusCall[1].body)).toEqual({ status: 'break' });
    });
    expect(queryByText('Update Duty Status')).toBeNull();
    expect(getByText('ON BREAK')).toBeTruthy();
  });

  it('keeps the local duty change when the status request fails offline', async () => {
    fetchMock.mockImplementation(async (url: string) => {
      if (String(url).includes('/drivers/me/status')) throw new Error('offline');
      return jsonRes(profilePayload);
    });

    const { getByText } = renderScreen();
    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());

    fireEvent.press(getByText('ON DUTY'));
    fireEvent.press(getByText('OFF DUTY'));

    expect(getByText('OFF DUTY')).toBeTruthy();
  });

  it('rejects a short phone number and routes a valid request to support', async () => {
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    const { getByText, getByPlaceholderText, queryByPlaceholderText, props } = renderScreen();
    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());

    fireEvent.press(getByText('Mobile Phone'));
    fireEvent.changeText(getByPlaceholderText('e.g. 9876543210'), '12345');
    fireEvent.press(getByText('Request via Support'));

    expect(notifySpy).toHaveBeenCalledWith({
      title: 'Error',
      message: 'Please enter a valid 10-digit mobile number.',
      tone: 'warning',
    });

    fireEvent.changeText(getByPlaceholderText('e.g. 9876543210'), '9876500000');
    fireEvent.changeText(getByPlaceholderText('e.g. Lost SIM / New Number'), 'Lost SIM');
    fireEvent.press(getByText('Request via Support'));

    // No self-service API exists: the request goes to the real support flow,
    // never a fabricated "Request Submitted" success.
    expect(props.onOpenSupport).toHaveBeenCalled();
    expect(queryByPlaceholderText('e.g. 9876543210')).toBeNull();
  });

  it('asks for confirmation before signing out', async () => {
    const confirmSpy = jest
      .spyOn(useNoticeStore.getState(), 'confirm')
      .mockResolvedValue(true);
    const { getByText, props } = renderScreen();
    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());

    fireEvent.press(getByText('SIGN OUT'));

    expect(confirmSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        title: 'SIGN OUT',
        message: 'End session on this device?',
        destructive: true,
      })
    );
    await waitFor(() => expect(props.onSignOut).toHaveBeenCalled());
  });

  it('changes the app language from the language sheet', async () => {
    const { getByText, queryByText } = renderScreen();
    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());

    fireEvent.press(getByText('App Language'));
    expect(getByText('भाषा चुनें / Select Language')).toBeTruthy();
    fireEvent.press(getByText('मराठी'));

    await waitFor(() => expect(useLanguageStore.getState().locale).toBe('mr'));
    expect(queryByText('भाषा चुनें / Select Language')).toBeNull();
  });

  it('toggles vernacular voice announcements', async () => {
    const { getByText } = renderScreen();
    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());

    expect(getByText('ENABLED (English)')).toBeTruthy();
    fireEvent.press(getByText('Vernacular Voice Announcements'));

    expect(VoiceAnnouncement.setEnabled).toHaveBeenCalledWith(false);
    expect(getByText('MUTED')).toBeTruthy();
  });

  it('routes back, document vault and support taps to their handlers', async () => {
    const { getByText, getByLabelText, props } = renderScreen();
    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());

    fireEvent.press(getByLabelText('Go back'));
    fireEvent.press(getByText('Document Vault'));
    fireEvent.press(getByText('Help & Support'));
    fireEvent.press(getByText('Report an Issue'));

    expect(props.onBack).toHaveBeenCalled();
    expect(props.onOpenDocumentVault).toHaveBeenCalled();
    expect(props.onOpenSupport).toHaveBeenCalled();
    expect(props.onOpenIssues).toHaveBeenCalled();
  });

  it('shows the manager cockpit switch only for manager roles', async () => {
    useAuthStore.setState({
      user: { id: 'u2', name: 'Manager', role: 'manager', email: 'm@example.com' },
    });

    const { getByTestId, getByText, props } = renderScreen();
    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());

    fireEvent.press(getByTestId('switch-to-manager-mode-btn'));
    expect(useAuthStore.getState().activeMode).toBe('manager');
    expect(props.onBack).toHaveBeenCalled();
  });

  it('hides the manager cockpit switch from drivers', async () => {
    const { getByText, queryByTestId } = renderScreen();
    await waitFor(() => expect(getByText('Suresh Patil')).toBeTruthy());

    expect(queryByTestId('switch-to-manager-mode-btn')).toBeNull();
  });
});
