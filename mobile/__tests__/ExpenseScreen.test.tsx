import React from 'react';
import { act, fireEvent, render, waitFor } from '@testing-library/react-native';
import * as ImagePicker from 'expo-image-picker';
import * as Location from 'expo-location';
import { ExpenseScreen } from '../src/components/ExpenseScreen';
import { useNoticeStore } from '../src/stores/noticeStore';
import { scanReceipt } from '../src/services/receiptScan';
import { OfflineQueue } from '../src/services/offlineQueue';
import { DB } from '../src/services/storage';
import { useAuthStore } from '../src/stores/authStore';

jest.mock('expo-image', () => ({ Image: 'Image' }));
jest.mock('../src/services/receiptScan', () => ({
  scanReceipt: jest.fn(),
  ServerReceiptOcrProvider: jest.fn(),
}));
jest.mock('../src/services/offlineQueue', () => ({
  OfflineQueue: { enqueueExpense: jest.fn() },
}));
jest.mock('../src/services/storage', () => ({
  DB: { saveOfflineExpense: jest.fn() },
}));
jest.mock('../src/services/formDataFile', () => ({
  filePart: jest.fn((uri: string) => ({ uri, name: 'file.jpg', type: 'image/jpeg' })),
}));

const fetchMock = jest.fn();
const originalFetch = global.fetch;

function jsonRes(body: unknown, ok = true, status = 200) {
  return { ok, status, json: async () => body };
}

function expenseCall() {
  return fetchMock.mock.calls.find(([url]) => String(url).endsWith('/api/v1/kharcha/expense'));
}

beforeEach(() => {
  jest.clearAllMocks();
  global.fetch = fetchMock as unknown as typeof fetch;
  useAuthStore.setState({ token: 'tok-1' });
  (scanReceipt as jest.Mock).mockResolvedValue({
    amount: null,
    vendor: null,
    category: 'other',
    dateHint: null,
  });
  (OfflineQueue.enqueueExpense as jest.Mock).mockResolvedValue(undefined);
  (DB.saveOfflineExpense as jest.Mock).mockResolvedValue(undefined);
  (Location.requestForegroundPermissionsAsync as jest.Mock).mockResolvedValue({
    status: 'granted',
    granted: true,
  });
  (Location.getCurrentPositionAsync as jest.Mock).mockResolvedValue({
    coords: { latitude: 19.076, longitude: 72.8777 },
  });
  (ImagePicker.requestMediaLibraryPermissionsAsync as jest.Mock).mockResolvedValue({
    granted: true,
    status: 'granted',
  });
  (ImagePicker.requestCameraPermissionsAsync as jest.Mock).mockResolvedValue({
    granted: true,
    status: 'granted',
  });
  (ImagePicker.launchImageLibraryAsync as jest.Mock).mockResolvedValue({
    canceled: true,
    assets: [],
  });
  (ImagePicker.launchCameraAsync as jest.Mock).mockResolvedValue({
    canceled: true,
    assets: [],
  });
});

afterAll(() => {
  global.fetch = originalFetch;
});

describe('ExpenseScreen', () => {
  it('keeps submit disabled until an amount is entered', () => {
    const { getByLabelText } = render(<ExpenseScreen tripId="trip-1" />);

    expect(getByLabelText('Submit expense').props.accessibilityState).toEqual({ disabled: true });
    fireEvent.press(getByLabelText('Submit expense'));
    expect(fetchMock).not.toHaveBeenCalled();

    fireEvent.changeText(getByLabelText('Amount in rupees'), '450');
    expect(getByLabelText('Submit expense').props.accessibilityState).toEqual({ disabled: false });
  });

  it('rejects zero and non-numeric amounts without calling the API', () => {
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    const { getByLabelText } = render(<ExpenseScreen tripId="trip-1" />);

    fireEvent.changeText(getByLabelText('Amount in rupees'), '0');
    fireEvent.press(getByLabelText('Submit expense'));
    expect(notifySpy).toHaveBeenCalledWith({
      title: 'Validation Error',
      message: 'Please enter a valid amount.',
      tone: 'warning',
    });

    fireEvent.changeText(getByLabelText('Amount in rupees'), 'abc');
    fireEvent.press(getByLabelText('Submit expense'));
    expect(notifySpy).toHaveBeenCalledTimes(2);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('requires a trip id before submitting', () => {
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    const { getByLabelText } = render(<ExpenseScreen />);

    fireEvent.changeText(getByLabelText('Amount in rupees'), '100');
    fireEvent.press(getByLabelText('Submit expense'));

    expect(notifySpy).toHaveBeenCalledWith({
      title: 'Validation Error',
      message: 'Trip ID is required.',
      tone: 'warning',
    });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('submits the expense with type, receipt, GPS and an idempotency key', async () => {
    const onComplete = jest.fn();
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    fetchMock.mockResolvedValue(jsonRes({ id: 'exp-42' }));
    (ImagePicker.launchImageLibraryAsync as jest.Mock).mockResolvedValue({
      canceled: false,
      assets: [{ uri: 'file:///receipt.jpg' }],
    });

    const { getByLabelText, getByText } = render(
      <ExpenseScreen tripId="trip-9" onComplete={onComplete} />
    );

    fireEvent.press(getByLabelText('Pick receipt photo from gallery'));
    await waitFor(() => expect(getByText('ATTACHED')).toBeTruthy());

    fireEvent.press(getByLabelText('Expense type TOLL'));
    fireEvent.changeText(getByLabelText('Amount in rupees'), '1250.50');
    fireEvent.changeText(getByLabelText('Expense notes'), 'Diesel at HPCL');

    await act(async () => {
      fireEvent.press(getByLabelText('Submit expense'));
    });

    await waitFor(() => expect(expenseCall()).toBeTruthy());
    const [url, init] = expenseCall()!;
    expect(url).toContain('/api/v1/kharcha/expense');
    expect(init.method).toBe('POST');
    expect(init.headers.Authorization).toBe('Bearer tok-1');
    const body = init.body as FormData;
    expect(body.getAll('trip_id')).toEqual(['trip-9']);
    expect(body.getAll('type')).toEqual(['toll']);
    expect(body.getAll('expense_type')).toEqual(['toll']);
    expect(body.getAll('amount')).toEqual(['1250.5']);
    expect(body.getAll('notes')).toEqual(['Diesel at HPCL']);
    expect(body.getAll('idempotency_key')[0]).toMatch(/^exp-\d+-/);
    expect(body.getAll('latitude')).toEqual(['19.076']);
    expect(body.getAll('longitude')).toEqual(['72.8777']);
    expect(body.getAll('receipt_photo')).toHaveLength(1);

    await waitFor(() =>
      expect(notifySpy).toHaveBeenCalledWith({
        title: 'Expense Submitted',
        message: expect.stringContaining('exp-42'),
        tone: 'success',
      })
    );
    expect(onComplete).toHaveBeenCalled();
  });

  it('omits GPS fields when location permission is denied', async () => {
    (Location.requestForegroundPermissionsAsync as jest.Mock).mockResolvedValue({
      status: 'denied',
      granted: false,
    });
    fetchMock.mockResolvedValue(jsonRes({ id: 'exp-7' }));

    const { getByLabelText } = render(<ExpenseScreen tripId="trip-7" />);
    fireEvent.changeText(getByLabelText('Amount in rupees'), '100');
    await act(async () => {
      fireEvent.press(getByLabelText('Submit expense'));
    });

    await waitFor(() => expect(expenseCall()).toBeTruthy());
    const body = expenseCall()![1].body as FormData;
    expect(body.getAll('latitude')).toHaveLength(0);
    expect(body.getAll('longitude')).toHaveLength(0);
  });

  it('queues the expense locally when the server rejects it', async () => {
    const onComplete = jest.fn();
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    fetchMock.mockResolvedValue({
      ok: false,
      status: 500,
      json: async () => ({ error: 'db down' }),
    });

    const { getByLabelText } = render(<ExpenseScreen tripId="trip-3" onComplete={onComplete} />);
    fireEvent.changeText(getByLabelText('Amount in rupees'), '700');
    await act(async () => {
      fireEvent.press(getByLabelText('Submit expense'));
    });

    await waitFor(() =>
      expect(OfflineQueue.enqueueExpense).toHaveBeenCalledWith(
        expect.objectContaining({
          trip_id: 'trip-3',
          expense_type: 'fuel',
          amount: 700,
          idempotency_key: expect.stringMatching(/^exp-\d+-/),
        })
      )
    );
    expect(DB.saveOfflineExpense).toHaveBeenCalledWith(
      expect.objectContaining({ trip_id: 'trip-3', amount: 700 })
    );
    expect(notifySpy).toHaveBeenCalledWith({
      title: 'Saved Offline',
      message: 'Expense queued offline. Will sync when back online.',
      tone: 'warning',
    });
    expect(notifySpy).not.toHaveBeenCalledWith(expect.objectContaining({ title: 'Expense Submitted' }));
    expect(onComplete).toHaveBeenCalled();
  });

  it('queues offline when the network request throws', async () => {
    fetchMock.mockRejectedValue(new Error('network down'));
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});

    const { getByLabelText } = render(<ExpenseScreen tripId="trip-4" />);
    fireEvent.changeText(getByLabelText('Amount in rupees'), '250');
    await act(async () => {
      fireEvent.press(getByLabelText('Submit expense'));
    });

    await waitFor(() => expect(OfflineQueue.enqueueExpense).toHaveBeenCalled());
    expect(notifySpy).toHaveBeenCalledWith(
      expect.objectContaining({ title: 'Saved Offline', tone: 'warning' })
    );
  });

  it('blocks the gallery picker when permission is denied', async () => {
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    (ImagePicker.requestMediaLibraryPermissionsAsync as jest.Mock).mockResolvedValue({
      granted: false,
      status: 'denied',
    });

    const { getByLabelText } = render(<ExpenseScreen tripId="trip-1" />);
    fireEvent.press(getByLabelText('Pick receipt photo from gallery'));

    await waitFor(() =>
      expect(notifySpy).toHaveBeenCalledWith({
        title: 'Permission Required',
        message: 'Gallery permission needed to attach receipt.',
        tone: 'warning',
      })
    );
    expect(ImagePicker.launchImageLibraryAsync).not.toHaveBeenCalled();
  });

  it('blocks the camera when permission is denied', async () => {
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    (ImagePicker.requestCameraPermissionsAsync as jest.Mock).mockResolvedValue({
      granted: false,
      status: 'denied',
    });

    const { getByLabelText } = render(<ExpenseScreen tripId="trip-1" />);
    fireEvent.press(getByLabelText('Take receipt photo with camera'));

    await waitFor(() =>
      expect(notifySpy).toHaveBeenCalledWith({
        title: 'Permission Required',
        message: 'Camera permission needed.',
        tone: 'warning',
      })
    );
    expect(ImagePicker.launchCameraAsync).not.toHaveBeenCalled();
  });

  it('prefills amount and notes from a scanned receipt', async () => {
    (scanReceipt as jest.Mock).mockResolvedValue({
      amount: 850,
      vendor: 'HPCL',
      category: 'fuel',
      dateHint: null,
    });
    (ImagePicker.launchImageLibraryAsync as jest.Mock).mockResolvedValue({
      canceled: false,
      assets: [{ uri: 'file:///receipt.jpg' }],
    });

    const { getByLabelText, getByDisplayValue } = render(<ExpenseScreen tripId="trip-1" />);
    fireEvent.press(getByLabelText('Pick receipt photo from gallery'));

    await waitFor(() => expect(getByDisplayValue('850')).toBeTruthy());
    expect(getByDisplayValue('HPCL · fuel')).toBeTruthy();
  });

  it('keeps the attached photo when OCR fails', async () => {
    (scanReceipt as jest.Mock).mockRejectedValue(new Error('OCR unavailable'));
    (ImagePicker.launchImageLibraryAsync as jest.Mock).mockResolvedValue({
      canceled: false,
      assets: [{ uri: 'file:///receipt.jpg' }],
    });

    const { getByLabelText, getByText } = render(<ExpenseScreen tripId="trip-1" />);
    fireEvent.press(getByLabelText('Pick receipt photo from gallery'));

    await waitFor(() => expect(getByText('ATTACHED')).toBeTruthy());
    expect(getByLabelText('Amount in rupees').props.value).toBe('');
  });

  it('asks before removing an attached receipt', async () => {
    const confirmSpy = jest
      .spyOn(useNoticeStore.getState(), 'confirm')
      .mockResolvedValue(true);
    (ImagePicker.launchImageLibraryAsync as jest.Mock).mockResolvedValue({
      canceled: false,
      assets: [{ uri: 'file:///receipt.jpg' }],
    });

    const { getByLabelText, getByText, queryByText } = render(<ExpenseScreen tripId="trip-1" />);
    fireEvent.press(getByLabelText('Pick receipt photo from gallery'));
    await waitFor(() => expect(getByText('ATTACHED')).toBeTruthy());

    fireEvent.press(getByLabelText('Remove receipt photo'));
    await waitFor(() =>
      expect(confirmSpy).toHaveBeenCalledWith({
        title: 'Remove receipt?',
        message: 'Remove the attached receipt photo?',
        confirmLabel: 'Remove',
        cancelLabel: 'Cancel',
        destructive: true,
      })
    );

    await waitFor(() => expect(queryByText('ATTACHED')).toBeNull());
    expect(getByText('GALLERY')).toBeTruthy();
  });

  it('asks the driver to confirm when the server OCR amount differs', async () => {
    const confirmSpy = jest
      .spyOn(useNoticeStore.getState(), 'confirm')
      .mockResolvedValue(true);
    const notifySpy = jest
      .spyOn(useNoticeStore.getState(), 'notify')
      .mockImplementation(() => {});
    fetchMock.mockImplementation(async (url: string) => {
      if (String(url).includes('/ocr')) return jsonRes({ ocr_amount: 900 });
      return jsonRes({ id: 'exp-9' });
    });
    (ImagePicker.launchImageLibraryAsync as jest.Mock).mockResolvedValue({
      canceled: false,
      assets: [{ uri: 'file:///receipt.jpg' }],
    });

    const { getByLabelText, getByText } = render(<ExpenseScreen tripId="trip-1" />);
    fireEvent.press(getByLabelText('Pick receipt photo from gallery'));
    await waitFor(() => expect(getByText('ATTACHED')).toBeTruthy());
    fireEvent.changeText(getByLabelText('Amount in rupees'), '1000');

    await act(async () => {
      fireEvent.press(getByLabelText('Submit expense'));
    });

    await waitFor(() =>
      expect(confirmSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          title: 'Receipt amount looks different',
          message: expect.stringContaining('₹900'),
        })
      )
    );
    await waitFor(() =>
      expect(notifySpy).toHaveBeenCalledWith(
        expect.objectContaining({
          title: 'Expense Submitted',
          message: expect.stringContaining('receipt amount noted for review'),
        })
      )
    );
  });
});
