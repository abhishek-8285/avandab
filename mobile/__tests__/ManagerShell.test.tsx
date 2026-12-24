import React from 'react';
import { fireEvent, render } from '@testing-library/react-native';
import { ManagerShell } from '../src/screens/manager/ManagerShell';

jest.mock('../src/screens/manager/ManagerDashboardScreen', () => {
  const React = jest.requireActual('react');
  const { Text } = jest.requireActual('react-native');
  return { ManagerDashboardScreen: () => React.createElement(Text, null, 'Dashboard Screen') };
});
jest.mock('../src/screens/manager/ManagerFleetScreen', () => {
  const React = jest.requireActual('react');
  const { Text } = jest.requireActual('react-native');
  return { ManagerFleetScreen: () => React.createElement(Text, null, 'Fleet Screen') };
});
jest.mock('../src/screens/manager/ManagerTripsScreen', () => {
  const React = jest.requireActual('react');
  const { Text } = jest.requireActual('react-native');
  return { ManagerTripsScreen: () => React.createElement(Text, null, 'Trips Screen') };
});
jest.mock('../src/screens/manager/ManagerApprovalsScreen', () => {
  const React = jest.requireActual('react');
  const { Text } = jest.requireActual('react-native');
  return { ManagerApprovalsScreen: () => React.createElement(Text, null, 'Approvals Screen') };
});

describe('ManagerShell', () => {
  it('starts on the dashboard tab', () => {
    const { getByText, getByTestId, queryByText } = render(<ManagerShell />);

    expect(getByText('Dashboard Screen')).toBeTruthy();
    expect(queryByText('Fleet Screen')).toBeNull();
    expect(getByTestId('tab-manager-dashboard').props.accessibilityState).toMatchObject({
      selected: true,
    });
  });

  it('renders the matching screen for every bottom tab press', () => {
    const { getByText, getByTestId, queryByText } = render(<ManagerShell />);

    fireEvent.press(getByTestId('tab-manager-fleet'));
    expect(getByText('Fleet Screen')).toBeTruthy();
    expect(queryByText('Dashboard Screen')).toBeNull();
    expect(getByTestId('tab-manager-fleet').props.accessibilityState).toMatchObject({
      selected: true,
    });
    expect(getByTestId('tab-manager-dashboard').props.accessibilityState).toMatchObject({
      selected: false,
    });

    fireEvent.press(getByTestId('tab-manager-trips'));
    expect(getByText('Trips Screen')).toBeTruthy();
    expect(queryByText('Fleet Screen')).toBeNull();

    fireEvent.press(getByTestId('tab-manager-approvals'));
    expect(getByText('Approvals Screen')).toBeTruthy();
    expect(queryByText('Trips Screen')).toBeNull();

    fireEvent.press(getByTestId('tab-manager-dashboard'));
    expect(getByText('Dashboard Screen')).toBeTruthy();
    expect(queryByText('Approvals Screen')).toBeNull();
  });
});
