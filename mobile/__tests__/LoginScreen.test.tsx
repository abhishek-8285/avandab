import React from 'react';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import { LoginScreen } from '../src/components/LoginScreen';
import { useAuthStore } from '../src/stores/authStore';

const originalFetch = global.fetch;
const fetchMock = jest.fn();

function jsonRes(body: unknown, ok = true, status = 200) {
  return {
    ok,
    status,
    json: async () => body,
    text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
  };
}

function renderLogin(overrides: Partial<React.ComponentProps<typeof LoginScreen>> = {}) {
  const props = {
    onLoginSuccess: jest.fn(),
    ...overrides,
  };
  const utils = render(<LoginScreen {...props} />);
  return { ...utils, props };
}

function fillCredentials(getByLabelText: (label: string) => any, email = 'driver@example.com', password = 'secret123') {
  fireEvent.changeText(getByLabelText('Email'), email);
  fireEvent.changeText(getByLabelText('Password'), password);
}

describe('LoginScreen', () => {
  beforeEach(() => {
    fetchMock.mockReset();
    global.fetch = fetchMock as unknown as typeof fetch;
    useAuthStore.setState({
      token: null,
      user: null,
      isAuthenticated: false,
      isLoading: false,
      activeMode: 'driver',
    });
  });

  afterEach(() => {
    global.fetch = originalFetch;
  });

  test('blocks submit with empty fields and does not call the API', () => {
    const { getByText, props } = renderLogin();

    fireEvent.press(getByText('ENTER DUTY'));

    expect(getByText('Please enter both email and password.')).toBeTruthy();
    expect(fetchMock).not.toHaveBeenCalled();
    expect(props.onLoginSuccess).not.toHaveBeenCalled();
  });

  test('blocks submit when only the email is filled', () => {
    const { getByLabelText, getByText } = renderLogin();

    fireEvent.changeText(getByLabelText('Email'), 'driver@example.com');
    fireEvent.press(getByText('ENTER DUTY'));

    expect(getByText('Please enter both email and password.')).toBeTruthy();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  test('signs in, stores the session and fetches the driver id on success', async () => {
    fetchMock
      .mockResolvedValueOnce(
        jsonRes({ token: 'tok_1', user_id: 'u_1', name: 'Raj', email: 'raj@avandab.com', role: 'driver' })
      )
      .mockResolvedValueOnce(jsonRes({ driver_id: 'drv_9' }));

    const { getByLabelText, getByText, props } = renderLogin();
    fillCredentials(getByLabelText);
    fireEvent.press(getByText('ENTER DUTY'));

    await waitFor(() => expect(props.onLoginSuccess).toHaveBeenCalledTimes(1));

    expect(fetchMock).toHaveBeenNthCalledWith(
      1,
      expect.stringContaining('/api/v1/auth/token'),
      expect.objectContaining({
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ email: 'driver@example.com', password: 'secret123' }),
      })
    );
    expect(fetchMock).toHaveBeenNthCalledWith(
      2,
      expect.stringContaining('/api/v1/drivers/me'),
      expect.objectContaining({ headers: { Authorization: 'Bearer tok_1' } })
    );

    const state = useAuthStore.getState();
    expect(state.token).toBe('tok_1');
    expect(state.isAuthenticated).toBe(true);
    expect(state.user).toEqual(
      expect.objectContaining({ id: 'u_1', name: 'Raj', email: 'raj@avandab.com', role: 'driver', driverId: 'drv_9' })
    );
  });

  test('still signs in when the driver profile lookup fails', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonRes({ token: 'tok_1', user_id: 'u_1' }))
      .mockRejectedValueOnce(new Error('profile offline'));

    const { getByLabelText, getByText, props } = renderLogin();
    fillCredentials(getByLabelText);
    fireEvent.press(getByText('ENTER DUTY'));

    await waitFor(() => expect(props.onLoginSuccess).toHaveBeenCalledTimes(1));
    expect(useAuthStore.getState().user?.driverId).toBeUndefined();
  });

  test('surfaces the server error text and stays on the form on a non-ok response', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes('invalid credentials', false, 401));

    const { getByLabelText, getByText, props } = renderLogin();
    fillCredentials(getByLabelText);
    fireEvent.press(getByText('ENTER DUTY'));

    await waitFor(() => expect(getByText('invalid credentials')).toBeTruthy());
    expect(props.onLoginSuccess).not.toHaveBeenCalled();
  });

  test('falls back to the localized HTTP error when the error body is empty', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes('', false, 500));

    const { getByLabelText, getByText } = renderLogin();
    fillCredentials(getByLabelText);
    fireEvent.press(getByText('ENTER DUTY'));

    await waitFor(() =>
      expect(getByText('Sign in failed. Check your connection and try again.')).toBeTruthy()
    );
  });

  test('rejects a response missing token or user id', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes({ user_id: 'u_1' }));

    const { getByLabelText, getByText, props } = renderLogin();
    fillCredentials(getByLabelText);
    fireEvent.press(getByText('ENTER DUTY'));

    await waitFor(() =>
      expect(
        getByText('Sign in failed: server response missing credentials. Please try again.')
      ).toBeTruthy()
    );
    expect(props.onLoginSuccess).not.toHaveBeenCalled();
  });

  test('shows the network error when the request throws', async () => {
    fetchMock.mockRejectedValueOnce(new Error('Network request failed'));

    const { getByLabelText, getByText, props } = renderLogin();
    fillCredentials(getByLabelText);
    fireEvent.press(getByText('ENTER DUTY'));

    await waitFor(() =>
      expect(getByText('Unable to reach the server. Check your connection and try again.')).toBeTruthy()
    );
    expect(props.onLoginSuccess).not.toHaveBeenCalled();
    expect(useAuthStore.getState().isAuthenticated).toBe(false);
  });

  test('toggles password visibility', () => {
    const { getByLabelText } = renderLogin();
    const passwordInput = getByLabelText('Password');

    expect(passwordInput.props.secureTextEntry).toBe(true);
    fireEvent.press(getByLabelText('Show password'));
    expect(getByLabelText('Password').props.secureTextEntry).toBe(false);
    fireEvent.press(getByLabelText('Hide password'));
    expect(getByLabelText('Password').props.secureTextEntry).toBe(true);
  });

  test('wires the forgot-password and register links', () => {
    const onForgotPassword = jest.fn();
    const onRegisterLink = jest.fn();
    const { getByLabelText } = renderLogin({ onForgotPassword, onRegisterLink });

    fireEvent.press(getByLabelText('Forgot password'));
    fireEvent.press(getByLabelText('Register for a driver account'));

    expect(onForgotPassword).toHaveBeenCalledTimes(1);
    expect(onRegisterLink).toHaveBeenCalledTimes(1);
  });

  test('hides the forgot-password link when no handler is given', () => {
    const { queryByLabelText } = renderLogin();

    expect(queryByLabelText('Forgot password')).toBeNull();
    expect(queryByLabelText('Register for a driver account')).toBeNull();
  });
});
