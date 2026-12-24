import React from 'react';
import { fireEvent, render } from '@testing-library/react-native';
import { GetStartedScreen } from '../src/components/GetStartedScreen';

describe('GetStartedScreen', () => {
  test('renders the hero copy and both entry points', () => {
    const { getByText, getByLabelText } = render(
      <GetStartedScreen onGetStarted={jest.fn()} onSignIn={jest.fn()} onOpenQRDemo={jest.fn()} />
    );

    expect(getByText('JOIN THE FLEET')).toBeTruthy();
    expect(getByText('AVANDAB NETWORK')).toBeTruthy();
    expect(getByText('Live trip assignments & dispatch updates')).toBeTruthy();
    expect(getByText('Photo & signature proof-of-delivery')).toBeTruthy();
    expect(getByText('Turn-by-turn navigation & GPS tracking')).toBeTruthy();
    expect(getByLabelText('Get started')).toBeTruthy();
    expect(getByLabelText('Sign in')).toBeTruthy();
  });

  test('get started and sign in call their own callbacks', () => {
    const onGetStarted = jest.fn();
    const onSignIn = jest.fn();
    const onOpenQRDemo = jest.fn();
    const { getByLabelText } = render(
      <GetStartedScreen
        onGetStarted={onGetStarted}
        onSignIn={onSignIn}
        onOpenQRDemo={onOpenQRDemo}
      />
    );

    fireEvent.press(getByLabelText('Get started'));
    expect(onGetStarted).toHaveBeenCalledTimes(1);
    expect(onSignIn).not.toHaveBeenCalled();

    fireEvent.press(getByLabelText('Sign in'));
    expect(onSignIn).toHaveBeenCalledTimes(1);
    expect(onGetStarted).toHaveBeenCalledTimes(1);
    expect(onOpenQRDemo).not.toHaveBeenCalled();
  });

  test('exposes the dev QR demo entry only in dev builds', () => {
    const onOpenQRDemo = jest.fn();
    const { getByLabelText, getByText } = render(
      <GetStartedScreen onGetStarted={jest.fn()} onSignIn={jest.fn()} onOpenQRDemo={onOpenQRDemo} />
    );

    // jest runs in dev, so the dev-only entry is present and wired.
    expect(getByText('QR SCANNER / GENERATOR (DEV)')).toBeTruthy();
    fireEvent.press(getByLabelText('Open QR demo'));
    expect(onOpenQRDemo).toHaveBeenCalledTimes(1);
  });
});
