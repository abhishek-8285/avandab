import React from 'react';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import { RegisterScreen } from '../src/components/RegisterScreen';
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

function renderRegister(overrides: Partial<React.ComponentProps<typeof RegisterScreen>> = {}) {
  const props = {
    onRegisterSuccess: jest.fn(),
    onBackToLogin: jest.fn(),
    ...overrides,
  };
  const utils = render(<RegisterScreen {...props} />);
  return { ...utils, props };
}

describe('RegisterScreen', () => {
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

  test('requires name, email and password before calling the API', () => {
    const { getByLabelText, getByText, props } = renderRegister();

    fireEvent.press(getByText('SUBMIT REGISTRATION'));

    expect(getByText('Please fill in your name, email and password.')).toBeTruthy();
    expect(fetchMock).not.toHaveBeenCalled();
    expect(props.onRegisterSuccess).not.toHaveBeenCalled();

    fireEvent.changeText(getByLabelText('Full name'), 'Rajesh Kumar');
    fireEvent.changeText(getByLabelText('Email'), 'raj@example.com');
    fireEvent.press(getByText('SUBMIT REGISTRATION'));

    expect(getByText('Please fill in your name, email and password.')).toBeTruthy();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  test('registers, stores the nested user and navigates on success', async () => {
    fetchMock.mockResolvedValueOnce(
      jsonRes({
        token: 'tok_reg',
        user: { id: 'u_7', name: 'Rajesh Kumar', role: 'driver', email: 'raj@example.com' },
      })
    );

    const { getByLabelText, getByText, props } = renderRegister();
    fireEvent.changeText(getByLabelText('Full name'), 'Rajesh Kumar');
    fireEvent.changeText(getByLabelText('Email'), 'raj@example.com');
    fireEvent.changeText(getByLabelText('Phone'), '9876543210');
    fireEvent.changeText(getByLabelText('Vehicle registration number'), '  MH-12-AB-9942  ');
    fireEvent.changeText(getByLabelText('Password'), 'secret123');
    fireEvent.press(getByText('SUBMIT REGISTRATION'));

    await waitFor(() => expect(props.onRegisterSuccess).toHaveBeenCalledTimes(1));

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/auth/register'),
      expect.objectContaining({ method: 'POST', headers: { 'Content-Type': 'application/json' } })
    );
    expect(JSON.parse(fetchMock.mock.calls[0][1].body)).toEqual({
      name: 'Rajesh Kumar',
      email: 'raj@example.com',
      phone: '9876543210',
      password: 'secret123',
      vehicle_number: 'MH-12-AB-9942',
    });

    const state = useAuthStore.getState();
    expect(state.token).toBe('tok_reg');
    expect(state.user).toEqual(
      expect.objectContaining({ id: 'u_7', name: 'Rajesh Kumar', role: 'driver', email: 'raj@example.com' })
    );
  });

  test('accepts the flat user_id response shape and omits a blank vehicle number', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes({ token: 'tok_flat', user_id: 'u_flat' }));

    const { getByLabelText, getByText, props } = renderRegister();
    fireEvent.changeText(getByLabelText('Full name'), 'Flat User');
    fireEvent.changeText(getByLabelText('Email'), 'flat@example.com');
    fireEvent.changeText(getByLabelText('Password'), 'secret123');
    fireEvent.press(getByText('SUBMIT REGISTRATION'));

    await waitFor(() => expect(props.onRegisterSuccess).toHaveBeenCalledTimes(1));
    const payload = JSON.parse(fetchMock.mock.calls[0][1].body);
    expect(payload.vehicle_number).toBeUndefined();
    expect(useAuthStore.getState().user?.id).toBe('u_flat');
    expect(useAuthStore.getState().user?.name).toBe('Flat User');
  });

  test('rejects a response without a token', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes({ user: { id: 'u_7' } }));

    const { getByLabelText, getByText, props } = renderRegister();
    fireEvent.changeText(getByLabelText('Full name'), 'Rajesh Kumar');
    fireEvent.changeText(getByLabelText('Email'), 'raj@example.com');
    fireEvent.changeText(getByLabelText('Password'), 'secret123');
    fireEvent.press(getByText('SUBMIT REGISTRATION'));

    await waitFor(() =>
      expect(getByText('Registration failed: no credentials returned. Please try again.')).toBeTruthy()
    );
    expect(props.onRegisterSuccess).not.toHaveBeenCalled();
  });

  test('rejects a token with no user id', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes({ token: 'tok_reg', user: {} }));

    const { getByLabelText, getByText, props } = renderRegister();
    fireEvent.changeText(getByLabelText('Full name'), 'Rajesh Kumar');
    fireEvent.changeText(getByLabelText('Email'), 'raj@example.com');
    fireEvent.changeText(getByLabelText('Password'), 'secret123');
    fireEvent.press(getByText('SUBMIT REGISTRATION'));

    await waitFor(() =>
      expect(getByText('Registration failed: account was not created. Please try again.')).toBeTruthy()
    );
    expect(props.onRegisterSuccess).not.toHaveBeenCalled();
  });

  test('surfaces the server error text on a non-ok response', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes('email already registered', false, 409));

    const { getByLabelText, getByText, props } = renderRegister();
    fireEvent.changeText(getByLabelText('Full name'), 'Rajesh Kumar');
    fireEvent.changeText(getByLabelText('Email'), 'raj@example.com');
    fireEvent.changeText(getByLabelText('Password'), 'secret123');
    fireEvent.press(getByText('SUBMIT REGISTRATION'));

    await waitFor(() => expect(getByText('email already registered')).toBeTruthy());
    expect(props.onRegisterSuccess).not.toHaveBeenCalled();
  });

  test('falls back to the HTTP message when the error body is empty', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes('', false, 500));

    const { getByLabelText, getByText } = renderRegister();
    fireEvent.changeText(getByLabelText('Full name'), 'Rajesh Kumar');
    fireEvent.changeText(getByLabelText('Email'), 'raj@example.com');
    fireEvent.changeText(getByLabelText('Password'), 'secret123');
    fireEvent.press(getByText('SUBMIT REGISTRATION'));

    await waitFor(() =>
      expect(
        getByText('Registration failed (HTTP 500). Check your details and try again.')
      ).toBeTruthy()
    );
  });

  test('shows the network error when the request throws', async () => {
    fetchMock.mockRejectedValueOnce(new Error('Network request failed'));

    const { getByLabelText, getByText, props } = renderRegister();
    fireEvent.changeText(getByLabelText('Full name'), 'Rajesh Kumar');
    fireEvent.changeText(getByLabelText('Email'), 'raj@example.com');
    fireEvent.changeText(getByLabelText('Password'), 'secret123');
    fireEvent.press(getByText('SUBMIT REGISTRATION'));

    await waitFor(() =>
      expect(getByText('Unable to reach the server. Check your connection and try again.')).toBeTruthy()
    );
    expect(props.onRegisterSuccess).not.toHaveBeenCalled();
  });

  test('back, cancel and sign-in affordances all return to login', () => {
    const { getAllByLabelText, getByLabelText, getByText, props } = renderRegister();

    fireEvent.press(getByLabelText('Cancel registration'));
    const backLinks = getAllByLabelText('Back to sign in');
    expect(backLinks).toHaveLength(2);
    fireEvent.press(backLinks[0]);
    fireEvent.press(getByText('SIGN IN'));

    expect(props.onBackToLogin).toHaveBeenCalledTimes(3);
    expect(props.onRegisterSuccess).not.toHaveBeenCalled();
  });
});
