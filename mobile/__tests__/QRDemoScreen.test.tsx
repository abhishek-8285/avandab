import React from 'react';
import { fireEvent, render } from '@testing-library/react-native';
import { useCameraPermissions } from 'expo-camera';
import { QRDemoScreen } from '../src/components/QRDemoScreen';

jest.mock('expo-camera', () => ({
  CameraView: 'CameraView',
  useCameraPermissions: jest.fn(),
}));

jest.mock('react-native-qrcode-svg', () => 'QRCode');

const mockUseCameraPermissions = useCameraPermissions as jest.Mock;

function cameraType(): any {
  return 'CameraView';
}

function qrType(): any {
  return 'QRCode';
}

describe('QRDemoScreen', () => {
  const requestPermission = jest.fn();

  beforeEach(() => {
    requestPermission.mockReset();
    mockUseCameraPermissions.mockReset();
  });

  test('renders the scanner when camera permission is granted', () => {
    mockUseCameraPermissions.mockReturnValue([{ granted: true, status: 'granted' }, requestPermission]);

    const { getByText, UNSAFE_getByType } = render(<QRDemoScreen />);

    expect(getByText('QR DEMO')).toBeTruthy();
    expect(UNSAFE_getByType(cameraType())).toBeTruthy();
    expect(getByText('Point camera at a QR code')).toBeTruthy();
    expect(requestPermission).not.toHaveBeenCalled();
  });

  test('asks for permission and shows the permission card when denied', () => {
    mockUseCameraPermissions.mockReturnValue([{ granted: false, status: 'denied' }, requestPermission]);

    const { getByText, getByLabelText, queryByText } = render(<QRDemoScreen />);

    // The scan tab effect requests permission automatically.
    expect(requestPermission).toHaveBeenCalledTimes(1);
    expect(getByText('CAMERA PERMISSION')).toBeTruthy();
    expect(queryByText('Point camera at a QR code')).toBeNull();

    fireEvent.press(getByLabelText('Allow camera access'));
    expect(requestPermission).toHaveBeenCalledTimes(2);
  });

  test('records a scanned QR code and clears it with scan again', () => {
    mockUseCameraPermissions.mockReturnValue([{ granted: true, status: 'granted' }, requestPermission]);

    const { getByText, getByLabelText, queryByText, UNSAFE_getByType } = render(<QRDemoScreen />);

    fireEvent(UNSAFE_getByType(cameraType()), 'barcodeScanned', {
      type: 'qr',
      data: 'https://avandab.com/trip/42',
    });

    expect(getByText('SCANNED')).toBeTruthy();
    expect(getByText('https://avandab.com/trip/42')).toBeTruthy();

    fireEvent.press(getByLabelText('Scan again'));

    expect(queryByText('SCANNED')).toBeNull();
    expect(queryByText('https://avandab.com/trip/42')).toBeNull();
  });

  test('ignores barcode events that are not QR codes', () => {
    mockUseCameraPermissions.mockReturnValue([{ granted: true, status: 'granted' }, requestPermission]);

    const { queryByText, UNSAFE_getByType } = render(<QRDemoScreen />);

    fireEvent(UNSAFE_getByType(cameraType()), 'barcodeScanned', {
      type: 'ean13',
      data: '5901234123457',
    });

    expect(queryByText('SCANNED')).toBeNull();
    expect(queryByText('5901234123457')).toBeNull();
  });

  test('switches to the generator tab, edits the value and resets the scan on return', () => {
    mockUseCameraPermissions.mockReturnValue([{ granted: true, status: 'granted' }, requestPermission]);

    const { getByLabelText, getByText, queryByText, UNSAFE_getByType } = render(<QRDemoScreen />);

    fireEvent(UNSAFE_getByType(cameraType()), 'barcodeScanned', { type: 'qr', data: 'scanned-value' });
    expect(getByText('SCANNED')).toBeTruthy();

    fireEvent.press(getByLabelText('Generate QR code'));

    expect(getByLabelText('Generate QR code').props.accessibilityState.selected).toBe(true);
    expect(getByLabelText('Scan QR code').props.accessibilityState.selected).toBe(false);
    expect(queryByText('SCANNED')).toBeNull();
    expect(UNSAFE_getByType(qrType()).props.value).toBe('https://avandab.com');

    fireEvent.changeText(getByLabelText('QR code value'), 'https://avandab.com/trip/7');
    expect(UNSAFE_getByType(qrType()).props.value).toBe('https://avandab.com/trip/7');

    fireEvent.press(getByLabelText('Scan QR code'));
    expect(queryByText('SCANNED')).toBeNull();
    expect(queryByText('scanned-value')).toBeNull();
  });

  test('feeds a blank value to the QR code when the input is cleared', () => {
    mockUseCameraPermissions.mockReturnValue([{ granted: true, status: 'granted' }, requestPermission]);

    const { getByLabelText, UNSAFE_getByType } = render(<QRDemoScreen />);

    fireEvent.press(getByLabelText('Generate QR code'));
    fireEvent.changeText(getByLabelText('QR code value'), '');

    expect(UNSAFE_getByType(qrType()).props.value).toBe(' ');
  });
});
