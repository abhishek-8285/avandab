import React from 'react';
import { act, render } from '@testing-library/react-native';
import { SplashScreen } from '../src/components/SplashScreen';

describe('SplashScreen', () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });

  afterEach(() => {
    jest.useRealTimers();
  });

  test('renders the brand and calls onFinish after the splash delay', () => {
    const onFinish = jest.fn();
    const { getByText } = render(<SplashScreen onFinish={onFinish} />);

    expect(getByText('AVANDAB')).toBeTruthy();
    expect(getByText('DRIVER OPS')).toBeTruthy();
    expect(getByText(/FLEET MOBILE/)).toBeTruthy();
    expect(onFinish).not.toHaveBeenCalled();

    act(() => {
      jest.advanceTimersByTime(249);
    });
    expect(onFinish).not.toHaveBeenCalled();

    act(() => {
      jest.advanceTimersByTime(1);
    });
    expect(onFinish).toHaveBeenCalledTimes(1);
  });

  test('cancels the finish timer when unmounted early', () => {
    const onFinish = jest.fn();
    const { unmount } = render(<SplashScreen onFinish={onFinish} />);

    unmount();

    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(onFinish).not.toHaveBeenCalled();
  });
});
