import React from 'react';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import { DriverOnboardingScreen } from '../src/features/driver-onboarding/screens/DriverOnboardingScreen';
import { useDriverOnboarding } from '../src/features/driver-onboarding/hooks/useDriverOnboarding';
import { OnboardingState } from '../src/features/driver-onboarding/types/onboarding';
import { useNoticeStore } from '../src/stores/noticeStore';

jest.mock('../src/features/driver-onboarding/hooks/useDriverOnboarding', () => ({
  useDriverOnboarding: jest.fn(),
}));

const mockedHook = useDriverOnboarding as jest.MockedFunction<typeof useDriverOnboarding>;

type HookValue = ReturnType<typeof useDriverOnboarding>;

const hookValue = (overrides: Partial<HookValue> = {}): HookValue => ({
  state: null,
  loading: false,
  submitting: false,
  error: null,
  refresh: jest.fn(),
  submitLicense: jest.fn().mockResolvedValue(undefined),
  submitVehicleClaim: jest.fn().mockResolvedValue('claim-1'),
  submitPayoutAccount: jest.fn().mockResolvedValue('acct-1'),
  submitForVerification: jest.fn().mockResolvedValue(undefined),
  ...overrides,
});

const sampleState = (overrides: Partial<OnboardingState> = {}): OnboardingState => ({
  driver_id: 'drv-1',
  current_step: 'profile',
  identity_status: 'pending',
  license_status: 'pending',
  vehicle_status: 'pending',
  bank_status: 'pending',
  overall_status: 'in_progress',
  completed_steps: [],
  requirements: [],
  can_submit: false,
  is_eligible: false,
  ...overrides,
});

const user = { name: 'Asha Rao', phone: '9876543210', email: 'asha@example.com' };

function renderScreen(onComplete = jest.fn()) {
  return render(<DriverOnboardingScreen token="tok-1" user={user} onComplete={onComplete} />);
}

beforeEach(() => {
  mockedHook.mockReturnValue(hookValue());
  useNoticeStore.setState({ notices: [], confirms: [] });
});

describe('DriverOnboardingScreen', () => {
  it('shows the syncing state while loading', () => {
    mockedHook.mockReturnValue(hookValue({ loading: true }));

    const { getByText, queryByText } = renderScreen();

    expect(getByText('Syncing onboarding state with Avandab...')).toBeTruthy();
    expect(queryByText('Driver Onboarding')).toBeNull();
  });

  it('renders the connection error card without hiding the wizard', () => {
    mockedHook.mockReturnValue(hookValue({ error: 'Network unavailable' }));

    const { getByText } = renderScreen();

    expect(getByText('Connection Note')).toBeTruthy();
    expect(getByText('Network unavailable')).toBeTruthy();
    expect(getByText('Driver Profile')).toBeTruthy();
  });

  it('walks profile → ownership → vehicle → KYC → bank → approval, forwarding each payload', async () => {
    const hook = hookValue();
    mockedHook.mockReturnValue(hook);
    const onComplete = jest.fn();
    const { getByLabelText, getByText } = renderScreen(onComplete);

    expect(getByLabelText('Full name').props.value).toBe('Asha Rao');

    fireEvent.press(getByText('Continue to Fleet Assignment →'));
    expect(getByText('Fleet Engagement Type')).toBeTruthy();

    fireEvent.press(getByText('Proceed with Vehicle Claim →'));
    expect(getByText('Claim Your Vehicle')).toBeTruthy();

    fireEvent.changeText(getByLabelText('Vehicle number'), 'MH12AB1234');
    fireEvent.press(getByText('Continue to KYC →'));
    await waitFor(() => expect(getByText('Driving License (KYC)')).toBeTruthy());
    expect(hook.submitVehicleClaim).toHaveBeenCalledWith({
      registrationNumber: 'MH12AB1234',
      ownershipType: 'owner_operator',
    });

    fireEvent.changeText(getByLabelText('Driving licence number'), 'DL-0420110012345');
    fireEvent.changeText(getByLabelText('Licensing authority'), 'Delhi RTO (DL04)');
    fireEvent.changeText(getByLabelText('Licence expiry date'), '2030-12-31');
    fireEvent.press(getByText('Continue to Banking →'));
    await waitFor(() => expect(getByText('Direct Payout Account')).toBeTruthy());
    expect(hook.submitLicense).toHaveBeenCalledWith(
      expect.objectContaining({ licenseNumber: 'DL-0420110012345' })
    );

    fireEvent.changeText(getByLabelText('Account holder name'), 'Rajesh Kumar');
    fireEvent.changeText(getByLabelText('Bank account number'), '123456789012');
    fireEvent.changeText(getByLabelText('Confirm bank account number'), '123456789012');
    fireEvent.changeText(getByLabelText('IFSC code'), 'SBIN0001234');
    fireEvent.press(getByText('Review Application →'));
    await waitFor(() => expect(getByText('Ready for Final Submission')).toBeTruthy());
    expect(hook.submitPayoutAccount).toHaveBeenCalledWith(
      expect.objectContaining({ accountNumber: '123456789012', ifscCode: 'SBIN0001234' })
    );

    fireEvent.press(getByText('Submit for Verification →'));
    await waitFor(() => expect(hook.submitForVerification).toHaveBeenCalledTimes(1));
    expect(onComplete).not.toHaveBeenCalled();
  });

  it('skips the vehicle claim for company drivers', async () => {
    const hook = hookValue();
    mockedHook.mockReturnValue(hook);
    const { getByText } = renderScreen();

    fireEvent.press(getByText('Continue to Fleet Assignment →'));
    fireEvent.press(getByText('Company Fleet Driver'));
    fireEvent.press(getByText('Proceed with Company Fleet →'));

    expect(getByText('Company Fleet Assignment')).toBeTruthy();
    fireEvent.press(getByText('Continue to KYC →'));

    await waitFor(() => expect(getByText('Driving License (KYC)')).toBeTruthy());
    expect(hook.submitVehicleClaim).not.toHaveBeenCalled();
  });

  it('navigates back from vehicle, KYC and bank steps', () => {
    mockedHook.mockReturnValue(hookValue({ state: sampleState({ current_step: 'vehicle_binding' }) }));
    const vehicle = renderScreen();
    expect(vehicle.getByText('Claim Your Vehicle')).toBeTruthy();
    fireEvent.press(vehicle.getByText('← Back'));
    expect(vehicle.getByText('Fleet Engagement Type')).toBeTruthy();

    mockedHook.mockReturnValue(hookValue({ state: sampleState({ current_step: 'kyc_documents' }) }));
    const kyc = renderScreen();
    expect(kyc.getByText('Driving License (KYC)')).toBeTruthy();
    fireEvent.press(kyc.getByText('← Back'));
    expect(kyc.getByText('Claim Your Vehicle')).toBeTruthy();

    mockedHook.mockReturnValue(hookValue({ state: sampleState({ current_step: 'bank_details' }) }));
    const bank = renderScreen();
    expect(bank.getByText('Direct Payout Account')).toBeTruthy();
    fireEvent.press(bank.getByText('← Back'));
    expect(bank.getByText('Driving License (KYC)')).toBeTruthy();
  });

  it('keeps the current step and alerts when a submission fails', async () => {
    const submitLicense = jest.fn().mockRejectedValue(new Error('licence expired'));
    mockedHook.mockReturnValue(
      hookValue({ state: sampleState({ current_step: 'kyc_documents' }), submitLicense })
    );
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    const { getByLabelText, getByText } = renderScreen();

    fireEvent.changeText(getByLabelText('Driving licence number'), 'DL-0420110012345');
    fireEvent.changeText(getByLabelText('Licensing authority'), 'Delhi RTO (DL04)');
    fireEvent.changeText(getByLabelText('Licence expiry date'), '2030-12-31');
    fireEvent.press(getByText('Continue to Banking →'));

    await waitFor(() =>
      expect(notifySpy).toHaveBeenCalledWith({
        title: 'License Error',
        message: 'licence expired',
        tone: 'danger',
      })
    );
    expect(getByText('Driving License (KYC)')).toBeTruthy();
  });

  it('re-hydrates the active step when the remote state changes', () => {
    mockedHook.mockReturnValue(hookValue({ state: sampleState({ current_step: 'bank_details' }) }));
    const { getByText, rerender } = renderScreen();
    expect(getByText('Direct Payout Account')).toBeTruthy();

    mockedHook.mockReturnValue(
      hookValue({ state: sampleState({ overall_status: 'submitted' }) })
    );
    rerender(<DriverOnboardingScreen token="tok-1" user={user} onComplete={jest.fn()} />);

    expect(getByText('Verification in Progress')).toBeTruthy();
  });

  it('wires pending-approval refresh, submit and fleet-entry callbacks', async () => {
    const refresh = jest.fn();
    const submitForVerification = jest.fn().mockResolvedValue(undefined);
    const onComplete = jest.fn();

    mockedHook.mockReturnValue(
      hookValue({
        state: sampleState({ overall_status: 'submitted' }),
        refresh,
        submitForVerification,
      })
    );
    const submitted = renderScreen(onComplete);
    fireEvent.press(submitted.getByText('Check Verification Status'));
    expect(refresh).toHaveBeenCalledTimes(1);

    mockedHook.mockReturnValue(
      hookValue({ state: sampleState({ overall_status: 'approved' }) })
    );
    const approved = renderScreen(onComplete);
    fireEvent.press(approved.getByText('Launch Fleet Dispatch Console'));
    expect(onComplete).toHaveBeenCalledTimes(1);
    expect(submitForVerification).not.toHaveBeenCalled();
  });
});
