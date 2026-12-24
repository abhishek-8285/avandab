import React from 'react';
import { useNoticeStore } from '../src/stores/noticeStore';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import * as ImagePicker from 'expo-image-picker';
import { IssuesScreen } from '../src/components/IssuesScreen';
import { useAuthStore } from '../src/stores/authStore';

jest.mock('../src/services/formDataFile', () => ({
  filePart: jest.fn((uri: string) => ({ uri, name: 'photo.jpg', type: 'image/jpeg' })),
}));

const fetchMock = jest.fn();
const originalFetch = global.fetch;

function jsonRes(body: unknown, ok = true, status = 200) {
  return { ok, status, json: async () => body };
}

const issue = {
  id: 'i1',
  category: 'vehicle',
  severity: 'high',
  message: 'Brake failure',
  status: 'open',
  created_at: '2026-12-01T10:00:00Z',
};

beforeEach(() => {
    useNoticeStore.setState({ notices: [], confirms: [] });
  jest.clearAllMocks();
  global.fetch = fetchMock as unknown as typeof fetch;
  fetchMock.mockResolvedValue(jsonRes({ issues: [] }));
  useAuthStore.setState({ token: 'tok-1' });
  (ImagePicker.requestCameraPermissionsAsync as jest.Mock).mockResolvedValue({
    granted: true,
    status: 'granted',
  });
  (ImagePicker.launchCameraAsync as jest.Mock).mockResolvedValue({ canceled: true, assets: [] });
});

afterAll(() => {
  global.fetch = originalFetch;
});

describe('IssuesScreen', () => {
  it('renders the issues returned by the driver endpoint', async () => {
    fetchMock.mockResolvedValue(jsonRes({ issues: [issue] }));

    const { getByText } = render(<IssuesScreen onBack={jest.fn()} />);

    await waitFor(() => expect(getByText('Brake failure')).toBeTruthy());
    expect(getByText('VEHICLE · HIGH · OPEN')).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/drivers/me/issues'),
      expect.objectContaining({ headers: { Authorization: 'Bearer tok-1' } })
    );
  });

  it('shows an honest empty state when nothing is reported', async () => {
    const { getByText } = render(<IssuesScreen onBack={jest.fn()} />);

    await waitFor(() => expect(getByText('Nothing reported yet.')).toBeTruthy());
  });

  it('keeps the list empty when the list request fails', async () => {
    fetchMock.mockRejectedValue(new Error('offline'));

    const { getByText } = render(<IssuesScreen onBack={jest.fn()} />);

    await waitFor(() => expect(getByText('Nothing reported yet.')).toBeTruthy());
  });

  it('requires a description before submitting', async () => {
    const { getByText } = render(<IssuesScreen onBack={jest.fn()} />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));

    fireEvent.press(getByText('SUBMIT TO OPERATIONS'));

    await waitFor(() => expect(useNoticeStore.getState().notices.map((n) => n.title)).toContain('Missing'));
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it('submits category, severity, trip link and refreshes the list', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonRes({ issues: [] }))
      .mockResolvedValueOnce(jsonRes({ success: true }))
      .mockResolvedValueOnce(jsonRes({ issues: [issue] }));

    const { getByText, getByPlaceholderText } = render(
      <IssuesScreen tripId="trip-5" onBack={jest.fn()} />
    );
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));

    fireEvent.press(getByText('ROAD'));
    fireEvent.press(getByText('HIGH'));
    fireEvent.changeText(getByPlaceholderText('Describe the issue…'), 'Oil leak on highway');
    fireEvent.press(getByText('SUBMIT TO OPERATIONS'));

    await waitFor(() => expect(useNoticeStore.getState().notices.map((n) => n.title)).toContain('Reported'));

    const post = fetchMock.mock.calls.find(([, init]) => init?.method === 'POST');
    expect(post).toBeTruthy();
    expect(post![0]).toContain('/api/v1/drivers/me/issues');
    expect(post![1].headers.Authorization).toBe('Bearer tok-1');
    const body = post![1].body as FormData;
    expect(body.getAll('message')).toEqual(['Oil leak on highway']);
    expect(body.getAll('category')).toEqual(['road']);
    expect(body.getAll('severity')).toEqual(['high']);
    expect(body.getAll('trip_id')).toEqual(['trip-5']);
    expect(getByPlaceholderText('Describe the issue…').props.value).toBe('');
    await waitFor(() => expect(getByText('Brake failure')).toBeTruthy());
  });

  it('surfaces a server error and keeps the driver message', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonRes({ issues: [] }))
      .mockResolvedValueOnce({ ok: false, status: 422, json: async () => ({ error: 'too short' }) });

    const { getByText, getByPlaceholderText } = render(<IssuesScreen onBack={jest.fn()} />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));

    fireEvent.changeText(getByPlaceholderText('Describe the issue…'), 'Oil leak');
    fireEvent.press(getByText('SUBMIT TO OPERATIONS'));

    await waitFor(() => expect(useNoticeStore.getState().notices.map((n) => n.message)).toContain('too short'));
    expect(getByPlaceholderText('Describe the issue…').props.value).toBe('Oil leak');
  });

  it('reports a network failure instead of pretending the issue was sent', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonRes({ issues: [] }))
      .mockRejectedValueOnce(new Error('offline'));

    const { getByText, getByPlaceholderText } = render(<IssuesScreen onBack={jest.fn()} />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));

    fireEvent.changeText(getByPlaceholderText('Describe the issue…'), 'Oil leak');
    fireEvent.press(getByText('SUBMIT TO OPERATIONS'));

    await waitFor(() => expect(useNoticeStore.getState().notices.map((n) => n.message)).toContain('offline'));
    expect(useNoticeStore.getState().notices.map((n) => n.title)).not.toContain('Reported');
  });

  it('does not open the camera when permission is denied', async () => {
    (ImagePicker.requestCameraPermissionsAsync as jest.Mock).mockResolvedValue({
      granted: false,
      status: 'denied',
    });

    const { getByText } = render(<IssuesScreen onBack={jest.fn()} />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));

    fireEvent.press(getByText('ATTACH PHOTO (OPTIONAL)'));

    await waitFor(() => expect(useNoticeStore.getState().notices.map((n) => n.title)).toContain('Permission Required'));
    expect(ImagePicker.launchCameraAsync).not.toHaveBeenCalled();
  });

  it('attaches a camera photo and sends it with the issue', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonRes({ issues: [] }))
      .mockResolvedValueOnce(jsonRes({ success: true }))
      .mockResolvedValueOnce(jsonRes({ issues: [] }));
    (ImagePicker.launchCameraAsync as jest.Mock).mockResolvedValue({
      canceled: false,
      assets: [{ uri: 'file:///issue.jpg' }],
    });

    const { getByText, getByPlaceholderText } = render(<IssuesScreen onBack={jest.fn()} />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));

    fireEvent.press(getByText('ATTACH PHOTO (OPTIONAL)'));
    await waitFor(() => expect(getByText('PHOTO ATTACHED')).toBeTruthy());

    fireEvent.changeText(getByPlaceholderText('Describe the issue…'), 'Broken mirror');
    fireEvent.press(getByText('SUBMIT TO OPERATIONS'));

    await waitFor(() => {
      const post = fetchMock.mock.calls.find(([, init]) => init?.method === 'POST');
      expect(post).toBeTruthy();
      const body = post![1].body as FormData;
      expect(body.getAll('photo')).toHaveLength(1);
    });
  });
});
