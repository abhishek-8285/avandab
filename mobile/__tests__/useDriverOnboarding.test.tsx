import { act, renderHook, waitFor } from '@testing-library/react-native';
import { useDriverOnboarding } from '../src/features/driver-onboarding/hooks/useDriverOnboarding';
import { onboardingApi } from '../src/features/driver-onboarding/api/onboardingApi';
import {
  BankAccountFormData,
  LicenseFormData,
  OnboardingState,
  VehicleClaimFormData,
} from '../src/features/driver-onboarding/types/onboarding';

jest.mock('../src/features/driver-onboarding/api/onboardingApi', () => ({
  onboardingApi: {
    fetchOnboardingState: jest.fn(),
    submitLicense: jest.fn(),
    submitVehicleClaim: jest.fn(),
    submitPayoutAccount: jest.fn(),
    submitForVerification: jest.fn(),
  },
}));

const mockedApi = onboardingApi as jest.Mocked<typeof onboardingApi>;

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

const license: LicenseFormData = {
  licenseNumber: 'DL0420110012345',
  issuingAuthority: 'Delhi RTO',
  issuedOn: '2020-01-01',
  expiresOn: '2030-12-31',
  classes: ['LMV', 'TRANS'],
};

const vehicle: VehicleClaimFormData = {
  registrationNumber: 'MH12AB1234',
  ownershipType: 'owner_operator',
};

const bank: BankAccountFormData = {
  accountHolderName: 'Rajesh Kumar',
  accountNumber: '123456789012',
  confirmAccountNumber: '123456789012',
  ifscCode: 'SBIN0001234',
  bankName: 'State Bank of India',
};

beforeEach(() => {
  mockedApi.fetchOnboardingState.mockResolvedValue(sampleState());
  mockedApi.submitLicense.mockResolvedValue(undefined);
  mockedApi.submitVehicleClaim.mockResolvedValue('claim-1');
  mockedApi.submitPayoutAccount.mockResolvedValue('acct-1');
  mockedApi.submitForVerification.mockResolvedValue(undefined);
});

describe('useDriverOnboarding', () => {
  it('does not touch the api without a token', () => {
    const { result } = renderHook(() => useDriverOnboarding());

    expect(result.current.loading).toBe(false);
    expect(result.current.state).toBeNull();
    expect(mockedApi.fetchOnboardingState).not.toHaveBeenCalled();
  });

  it('loads remote state for a token and stops loading', async () => {
    const { result } = renderHook(() => useDriverOnboarding('tok-1'));

    await waitFor(() => expect(result.current.loading).toBe(false));

    expect(mockedApi.fetchOnboardingState).toHaveBeenCalledWith('tok-1');
    expect(result.current.state).toEqual(sampleState());
    expect(result.current.error).toBeNull();
  });

  it('surfaces a server error and stops loading', async () => {
    mockedApi.fetchOnboardingState.mockRejectedValue(new Error('500 Internal Server Error'));

    const { result } = renderHook(() => useDriverOnboarding('tok-1'));

    await waitFor(() => expect(result.current.error).toBe('500 Internal Server Error'));
    expect(result.current.loading).toBe(false);
    expect(result.current.state).toBeNull();
  });

  it('surfaces an offline network error', async () => {
    mockedApi.fetchOnboardingState.mockRejectedValue(new TypeError('Network request failed'));

    const { result } = renderHook(() => useDriverOnboarding('tok-1'));

    await waitFor(() => expect(result.current.error).toBe('Network request failed'));
    expect(result.current.loading).toBe(false);
  });

  it('falls back to a readable message when the error carries none', async () => {
    mockedApi.fetchOnboardingState.mockRejectedValue({});

    const { result } = renderHook(() => useDriverOnboarding('tok-1'));

    await waitFor(() =>
      expect(result.current.error).toBe('Could not connect to onboarding service')
    );
  });

  it('submits the license, refreshes state and clears the submitting flag', async () => {
    const updated = sampleState({ current_step: 'bank_details' });
    mockedApi.fetchOnboardingState
      .mockResolvedValueOnce(sampleState())
      .mockResolvedValueOnce(updated);

    const { result } = renderHook(() => useDriverOnboarding('tok-1'));
    await waitFor(() => expect(result.current.loading).toBe(false));

    await act(async () => {
      await result.current.submitLicense(license);
    });

    expect(mockedApi.submitLicense).toHaveBeenCalledWith('tok-1', license);
    expect(mockedApi.fetchOnboardingState).toHaveBeenCalledTimes(2);
    expect(result.current.state).toEqual(updated);
    expect(result.current.submitting).toBe(false);
  });

  it('routes vehicle, payout and final submission through the api', async () => {
    const { result } = renderHook(() => useDriverOnboarding('tok-1'));
    await waitFor(() => expect(result.current.loading).toBe(false));

    await act(async () => {
      await result.current.submitVehicleClaim(vehicle);
    });
    await act(async () => {
      await result.current.submitPayoutAccount(bank);
    });
    await act(async () => {
      await result.current.submitForVerification();
    });

    expect(mockedApi.submitVehicleClaim).toHaveBeenCalledWith('tok-1', vehicle);
    expect(mockedApi.submitPayoutAccount).toHaveBeenCalledWith('tok-1', bank);
    expect(mockedApi.submitForVerification).toHaveBeenCalledWith('tok-1');
    expect(result.current.submitting).toBe(false);
  });

  it('rethrows a submit failure, records it and clears submitting', async () => {
    mockedApi.submitLicense.mockRejectedValue(new Error('license rejected'));

    const { result } = renderHook(() => useDriverOnboarding('tok-1'));
    await waitFor(() => expect(result.current.loading).toBe(false));

    await act(async () => {
      await expect(result.current.submitLicense(license)).rejects.toThrow('license rejected');
    });

    expect(result.current.error).toBe('license rejected');
    expect(result.current.submitting).toBe(false);
  });

  it('refresh re-fetches and replaces the state', async () => {
    const { result } = renderHook(() => useDriverOnboarding('tok-1'));
    await waitFor(() => expect(result.current.loading).toBe(false));

    mockedApi.fetchOnboardingState.mockResolvedValue(sampleState({ overall_status: 'submitted' }));
    await act(async () => {
      await result.current.refresh();
    });

    expect(result.current.state?.overall_status).toBe('submitted');
  });
});
