import React from 'react';
import { fireEvent, render } from '@testing-library/react-native';
import { OnboardingOverviewScreen } from '../src/components/OnboardingOverviewScreen';

describe('OnboardingOverviewScreen', () => {
  test('renders the first onboarding step with its headline and description', () => {
    const { getByText } = render(
      <OnboardingOverviewScreen onNext={jest.fn()} onSkip={jest.fn()} />
    );

    expect(getByText('ONBOARDING · 01/02')).toBeTruthy();
    expect(getByText('DISPATCH READY')).toBeTruthy();
    expect(
      getByText(
        'Receive assigned trips, get real-time dispatch updates and navigate to delivery with live GPS guidance.'
      )
    ).toBeTruthy();
    expect(getByText('NEXT')).toBeTruthy();
    expect(getByText('SKIP')).toBeTruthy();
  });

  test('next advances and skip skips, each calling only its own prop', () => {
    const onNext = jest.fn();
    const onSkip = jest.fn();
    const { getByText } = render(
      <OnboardingOverviewScreen onNext={onNext} onSkip={onSkip} />
    );

    fireEvent.press(getByText('NEXT'));
    expect(onNext).toHaveBeenCalledTimes(1);
    expect(onSkip).not.toHaveBeenCalled();

    fireEvent.press(getByText('SKIP'));
    expect(onSkip).toHaveBeenCalledTimes(1);
    expect(onNext).toHaveBeenCalledTimes(1);
  });
});
