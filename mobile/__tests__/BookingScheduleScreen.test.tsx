import React from 'react';
import { TouchableOpacity } from 'react-native';
import { fireEvent, render } from '@testing-library/react-native';
import { BookingScheduleScreen } from '../src/components/BookingScheduleScreen';

describe('BookingScheduleScreen', () => {
  test('renders the final onboarding step with its headline and CTA', () => {
    const { getByText } = render(<BookingScheduleScreen onNext={jest.fn()} onBack={jest.fn()} />);

    expect(getByText('ONBOARDING · 02/02')).toBeTruthy();
    expect(getByText('SHIFT SCHEDULING')).toBeTruthy();
    expect(
      getByText(
        'Track assigned routes, shift windows, and pickup slots in a unified dispatch calendar with real-time updates.'
      )
    ).toBeTruthy();
    expect(getByText('FINISH')).toBeTruthy();
  });

  test('finishing calls onNext, never onBack', () => {
    const onNext = jest.fn();
    const onBack = jest.fn();
    const { getByText } = render(<BookingScheduleScreen onNext={onNext} onBack={onBack} />);

    fireEvent.press(getByText('FINISH'));

    expect(onNext).toHaveBeenCalledTimes(1);
    expect(onBack).not.toHaveBeenCalled();
  });

  test('the header back control calls onBack, never onNext', () => {
    const onNext = jest.fn();
    const onBack = jest.fn();
    const { UNSAFE_getAllByType } = render(
      <BookingScheduleScreen onNext={onNext} onBack={onBack} />
    );

    const backButton = UNSAFE_getAllByType(TouchableOpacity)[0];
    fireEvent.press(backButton);

    expect(onBack).toHaveBeenCalledTimes(1);
    expect(onNext).not.toHaveBeenCalled();
  });
});
