import React from 'react';
import { fireEvent, render } from '@testing-library/react-native';
import { PendingApprovalStep } from '../src/features/driver-onboarding/components/PendingApprovalStep';
import { OnboardingState } from '../src/features/driver-onboarding/types/onboarding';

const baseState: OnboardingState = {
  driver_id: 'drv-1',
  current_step: 'pending_approval',
  identity_status: 'verified',
  license_status: 'pending',
  vehicle_status: 'pending_claim_review',
  bank_status: 'pending',
  overall_status: 'in_progress',
  completed_steps: [],
  requirements: [],
  can_submit: true,
  is_eligible: false,
};

const state = (overrides: Partial<OnboardingState> = {}): OnboardingState => ({
  ...baseState,
  ...overrides,
});

interface PropsOverrides {
  state?: OnboardingState | null;
  submitting?: boolean;
  onRefresh?: jest.Mock;
  onSubmitForVerification?: jest.Mock;
  onEditStep?: jest.Mock;
  onEnterFleet?: jest.Mock;
}

function renderStep(overrides: PropsOverrides = {}) {
  const props = {
    state: state(),
    submitting: false,
    onRefresh: jest.fn(),
    onSubmitForVerification: jest.fn(),
    onEditStep: jest.fn(),
    onEnterFleet: jest.fn(),
    ...overrides,
  };
  const view = render(<PendingApprovalStep {...props} />);
  return { ...view, props };
}

describe('PendingApprovalStep', () => {
  it('shows the ready banner and submits for verification while in progress', () => {
    const { getByText, props } = renderStep();

    expect(getByText('Ready for Final Submission')).toBeTruthy();
    expect(getByText('Driving License: pending')).toBeTruthy();
    expect(getByText('Vehicle Registration / RC: pending_claim_review')).toBeTruthy();
    expect(getByText('Direct Payout Account: pending')).toBeTruthy();

    fireEvent.press(getByText('Submit for Verification →'));

    expect(props.onSubmitForVerification).toHaveBeenCalledTimes(1);
    expect(props.onRefresh).not.toHaveBeenCalled();
  });

  it('falls back to the in-progress banner and Pending checklist when state is null', () => {
    const { getByText } = renderStep({ state: null });

    expect(getByText('Ready for Final Submission')).toBeTruthy();
    expect(getByText('Driving License: Pending')).toBeTruthy();
    expect(getByText('Submit for Verification →')).toBeTruthy();
  });

  it('shows the verification banner and refreshes when already submitted', () => {
    const { getByText, props } = renderStep({ state: state({ overall_status: 'submitted' }) });

    expect(getByText('Verification in Progress')).toBeTruthy();
    fireEvent.press(getByText('Check Verification Status'));

    expect(props.onRefresh).toHaveBeenCalledTimes(1);
    expect(props.onSubmitForVerification).not.toHaveBeenCalled();
  });

  it('replaces the submitted CTA with a spinner while submitting', () => {
    const { queryByText } = renderStep({
      state: state({ overall_status: 'submitted' }),
      submitting: true,
    });

    expect(queryByText('Check Verification Status')).toBeNull();
    expect(queryByText('Submit for Verification →')).toBeNull();
  });

  it('shows the approved banner and launches the fleet when approved', () => {
    const { getByText, props } = renderStep({ state: state({ overall_status: 'approved' }) });

    expect(getByText('Verified & Approved')).toBeTruthy();
    fireEvent.press(getByText('Launch Fleet Dispatch Console'));

    expect(props.onEnterFleet).toHaveBeenCalledTimes(1);
  });

  it('treats an eligible driver as approved even before the overall status flips', () => {
    const { getByText, queryByText } = renderStep({ state: state({ is_eligible: true }) });

    expect(getByText('Verified & Approved')).toBeTruthy();
    expect(getByText('Launch Fleet Dispatch Console')).toBeTruthy();
    expect(queryByText('Submit for Verification →')).toBeNull();
  });

  it('shows the rejection reason and keeps the submit CTA for a rejected application', () => {
    const { getByText } = renderStep({
      state: state({ overall_status: 'rejected', rejection_reason: 'RC photo is blurry' }),
    });

    expect(getByText('Action Required / Rejected')).toBeTruthy();
    expect(getByText('RC photo is blurry')).toBeTruthy();
    expect(getByText('Submit for Verification →')).toBeTruthy();
  });

  it('routes every unverified checklist item to its edit step', () => {
    const { getByLabelText, props } = renderStep();

    fireEvent.press(getByLabelText('Edit driving license details'));
    fireEvent.press(getByLabelText('Edit vehicle registration details'));
    fireEvent.press(getByLabelText('Edit payout account details'));

    expect(props.onEditStep).toHaveBeenNthCalledWith(1, 'kyc_documents');
    expect(props.onEditStep).toHaveBeenNthCalledWith(2, 'vehicle_binding');
    expect(props.onEditStep).toHaveBeenNthCalledWith(3, 'bank_details');
  });

  it('hides edit actions once every item is verified', () => {
    const { queryByLabelText } = renderStep({
      state: state({ license_status: 'verified', vehicle_status: 'approved', bank_status: 'verified' }),
    });

    expect(queryByLabelText('Edit driving license details')).toBeNull();
    expect(queryByLabelText('Edit vehicle registration details')).toBeNull();
    expect(queryByLabelText('Edit payout account details')).toBeNull();
  });
});
