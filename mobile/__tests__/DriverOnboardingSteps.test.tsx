import React from 'react';
import { fireEvent, render } from '@testing-library/react-native';
import { useNoticeStore } from '../src/stores/noticeStore';
import { ProfileStep } from '../src/features/driver-onboarding/components/ProfileStep';
import { OwnershipStep } from '../src/features/driver-onboarding/components/OwnershipStep';
import { VehicleBindingStep } from '../src/features/driver-onboarding/components/VehicleBindingStep';
import { KycDocumentsStep } from '../src/features/driver-onboarding/components/KycDocumentsStep';
import { BankDetailsStep } from '../src/features/driver-onboarding/components/BankDetailsStep';
import { OnboardingProgress } from '../src/features/driver-onboarding/components/OnboardingProgress';

describe('ProfileStep', () => {
  const initialData = { name: 'Asha Rao', phone: '9876543210', email: 'asha@example.com' };

  it('keeps the registered phone read-only and submits prefilled data with the default language', () => {
    const onNext = jest.fn();
    const { getByLabelText, getByText } = render(
      <ProfileStep initialData={initialData} onNext={onNext} />
    );

    const phone = getByLabelText('Phone number');
    expect(phone.props.value).toBe('9876543210');
    expect(phone.props.editable).toBe(false);

    fireEvent.press(getByText('Continue to Fleet Assignment →'));

    expect(onNext).toHaveBeenCalledWith({ ...initialData, preferredLanguage: 'English' });
  });

  it('forwards edited name/email and the selected dispatch language', () => {
    const onNext = jest.fn();
    const { getByLabelText, getByText } = render(
      <ProfileStep initialData={initialData} onNext={onNext} />
    );

    fireEvent.changeText(getByLabelText('Full name'), 'Ravi Sharma');
    fireEvent.changeText(getByLabelText('Email address'), 'ravi@example.com');
    fireEvent.press(getByText('हिंदी (Hindi)'));
    fireEvent.press(getByText('Continue to Fleet Assignment →'));

    expect(onNext).toHaveBeenCalledWith({
      name: 'Ravi Sharma',
      phone: '9876543210',
      email: 'ravi@example.com',
      preferredLanguage: 'हिंदी (Hindi)',
    });
  });
});

describe('OwnershipStep', () => {
  it('defaults to owner-operator and reports the selected engagement type', () => {
    const onSelect = jest.fn();
    const { getByText } = render(<OwnershipStep onSelect={onSelect} />);

    expect(getByText('Proceed with Vehicle Claim →')).toBeTruthy();
    fireEvent.press(getByText('Proceed with Vehicle Claim →'));

    expect(onSelect).toHaveBeenCalledWith('owner_operator');
  });

  it('switches to company driver and updates the proceed label', () => {
    const onSelect = jest.fn();
    const { getByText } = render(<OwnershipStep onSelect={onSelect} />);

    fireEvent.press(getByText('Company Fleet Driver'));
    expect(getByText('Proceed with Company Fleet →')).toBeTruthy();
    fireEvent.press(getByText('Proceed with Company Fleet →'));

    expect(onSelect).toHaveBeenCalledWith('company_driver');
  });
});

describe('VehicleBindingStep', () => {
  it('blocks an invalid owner-operator plate and keeps the user on the step', () => {
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    const onNext = jest.fn();
    const { getByLabelText, getByText } = render(
      <VehicleBindingStep ownershipType="owner_operator" onNext={onNext} onBack={jest.fn()} />
    );

    fireEvent.press(getByText('Continue to KYC →'));
    expect(notifySpy).toHaveBeenCalledWith({
      title: 'Invalid Vehicle Number',
      message: expect.any(String),
      tone: 'warning',
    });
    expect(onNext).not.toHaveBeenCalled();

    fireEvent.changeText(getByLabelText('Vehicle number'), 'MH12');
    fireEvent.press(getByText('Continue to KYC →'));
    expect(notifySpy).toHaveBeenCalledTimes(2);
    expect(onNext).not.toHaveBeenCalled();
  });

  it('submits a normalized owner-operator plate and supports back navigation', () => {
    const onNext = jest.fn();
    const onBack = jest.fn();
    const { getByLabelText, getByText } = render(
      <VehicleBindingStep ownershipType="owner_operator" onNext={onNext} onBack={onBack} />
    );

    fireEvent.changeText(getByLabelText('Vehicle number'), 'mh12ab1234');
    fireEvent.press(getByText('Continue to KYC →'));
    expect(onNext).toHaveBeenCalledWith({
      registrationNumber: 'MH12AB1234',
      ownershipType: 'owner_operator',
    });

    fireEvent.press(getByText('← Back'));
    expect(onBack).toHaveBeenCalledTimes(1);
  });

  it('skips the plate for company drivers and submits the dispatcher-assigned marker', () => {
    const onNext = jest.fn();
    const { queryByLabelText, getByText } = render(
      <VehicleBindingStep ownershipType="company_driver" onNext={onNext} onBack={jest.fn()} />
    );

    expect(queryByLabelText('Vehicle number')).toBeNull();
    fireEvent.press(getByText('Continue to KYC →'));

    expect(onNext).toHaveBeenCalledWith({
      registrationNumber: 'COMPANY-ASSIGNED',
      ownershipType: 'company_driver',
    });
  });
});

describe('KycDocumentsStep', () => {
  it('blocks an invalid driving licence number', () => {
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    const onNext = jest.fn();
    const { getByText } = render(<KycDocumentsStep onNext={onNext} onBack={jest.fn()} />);

    fireEvent.press(getByText('Continue to Banking →'));

    expect(notifySpy).toHaveBeenCalledWith({
      title: 'Invalid Driving License',
      message: expect.any(String),
      tone: 'warning',
    });
    expect(onNext).not.toHaveBeenCalled();
  });

  it('submits the normalized licence payload and supports back navigation', () => {
    const onNext = jest.fn();
    const onBack = jest.fn();
    const { getByLabelText, getByText } = render(
      <KycDocumentsStep onNext={onNext} onBack={onBack} />
    );

    fireEvent.changeText(getByLabelText('Driving licence number'), 'dl-0420110012345');
    fireEvent.changeText(getByLabelText('Licensing authority'), 'Delhi RTO (DL04)');
    fireEvent.changeText(getByLabelText('Licence expiry date'), '2030-12-31');
    fireEvent.press(getByText('Continue to Banking →'));

    expect(onNext).toHaveBeenCalledWith({
      licenseNumber: 'DL-0420110012345',
      issuingAuthority: 'Delhi RTO (DL04)',
      issuedOn: '',
      expiresOn: '2030-12-31',
      classes: ['LMV', 'TRANS'],
    });

    fireEvent.press(getByText('← Back'));
    expect(onBack).toHaveBeenCalledTimes(1);
  });

  it('toggles endorsed classes but never lets the last class be removed', () => {
    const onNext = jest.fn();
    const { getByLabelText, getByText } = render(
      <KycDocumentsStep onNext={onNext} onBack={jest.fn()} />
    );

    fireEvent.press(getByText('HMV')); // add: LMV, TRANS, HMV
    fireEvent.press(getByText('LMV')); // remove: TRANS, HMV
    fireEvent.press(getByText('HMV')); // remove: TRANS
    fireEvent.press(getByText('TRANS')); // last remaining class: guarded

    fireEvent.changeText(getByLabelText('Driving licence number'), 'DL0420110012345');
    fireEvent.changeText(getByLabelText('Licensing authority'), 'Delhi RTO (DL04)');
    fireEvent.changeText(getByLabelText('Licence expiry date'), '2030-12-31');
    fireEvent.press(getByText('Continue to Banking →'));

    expect(onNext).toHaveBeenCalledWith(expect.objectContaining({ classes: ['TRANS'] }));
  });
});

describe('BankDetailsStep', () => {
  const fill = (
    getByLabelText: (label: string) => any,
    values: { holder: string; account: string; confirm: string; ifsc: string }
  ) => {
    fireEvent.changeText(getByLabelText('Account holder name'), values.holder);
    fireEvent.changeText(getByLabelText('Bank account number'), values.account);
    fireEvent.changeText(getByLabelText('Confirm bank account number'), values.confirm);
    fireEvent.changeText(getByLabelText('IFSC code'), values.ifsc);
  };

  it.each([
    ['missing holder name', { holder: '', account: '1234567890', confirm: '1234567890', ifsc: 'SBIN0001234' }, 'Holder Name Required'],
    ['non-numeric account', { holder: 'Rajesh', account: 'abc123', confirm: 'abc123', ifsc: 'SBIN0001234' }, 'Invalid Account'],
    ['mismatched confirmation', { holder: 'Rajesh', account: '1234567890', confirm: '1234567891', ifsc: 'SBIN0001234' }, 'Mismatch'],
    ['short IFSC', { holder: 'Rajesh', account: '1234567890', confirm: '1234567890', ifsc: 'AB' }, 'Invalid IFSC'],
  ])('blocks submission for %s', (_case, values, expectedTitle) => {
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    const onNext = jest.fn();
    const { getByLabelText, getByText } = render(
      <BankDetailsStep onNext={onNext} onBack={jest.fn()} />
    );

    fill(getByLabelText, values);
    fireEvent.press(getByText('Review Application →'));

    expect(notifySpy).toHaveBeenCalledWith({
      title: expectedTitle,
      message: expect.any(String),
      tone: 'warning',
    });
    expect(onNext).not.toHaveBeenCalled();
  });

  it('submits the trimmed payout payload and supports back navigation', () => {
    const onNext = jest.fn();
    const onBack = jest.fn();
    const { getByLabelText, getByText } = render(
      <BankDetailsStep onNext={onNext} onBack={onBack} />
    );

    fill(getByLabelText, {
      holder: '  Rajesh Kumar  ',
      account: '123456789012',
      confirm: '123456789012',
      ifsc: 'sbin0001234',
    });
    fireEvent.changeText(getByLabelText('Bank name'), 'HDFC Bank');
    fireEvent.press(getByText('Review Application →'));

    expect(onNext).toHaveBeenCalledWith({
      accountHolderName: 'Rajesh Kumar',
      accountNumber: '123456789012',
      confirmAccountNumber: '123456789012',
      ifscCode: 'SBIN0001234',
      bankName: 'HDFC Bank',
    });

    fireEvent.press(getByText('← Back'));
    expect(onBack).toHaveBeenCalledTimes(1);
  });
});

describe('OnboardingProgress', () => {
  const checkIcons = (query: {
    UNSAFE_queryAllByProps: (props: { [key: string]: unknown }) => unknown[];
  }) => query.UNSAFE_queryAllByProps({ name: 'check' }).length;

  it('renders every step label starting at the profile step', () => {
    const { getByText } = render(<OnboardingProgress currentStep="profile" completedSteps={[]} />);

    ['Profile', 'Type', 'Vehicle', 'KYC / DL', 'Bank', 'Review'].forEach((label) =>
      expect(getByText(label)).toBeTruthy()
    );
    expect(getByText('1')).toBeTruthy();
    expect(getByText('6')).toBeTruthy();
  });

  it('marks earlier steps done with a check instead of their number', () => {
    const { getByText, queryByText, ...query } = render(
      <OnboardingProgress currentStep="vehicle_binding" completedSteps={[]} />
    );

    expect(checkIcons(query)).toBe(2);
    expect(queryByText('1')).toBeNull();
    expect(queryByText('2')).toBeNull();
    expect(getByText('3')).toBeTruthy();
    expect(getByText('6')).toBeTruthy();
  });

  it('honours backend completed steps, including steps ahead of the current one', () => {
    const { getByText, queryByText, ...query } = render(
      <OnboardingProgress currentStep="profile" completedSteps={['bank_details']} />
    );

    expect(checkIcons(query)).toBe(1);
    expect(queryByText('5')).toBeNull();
    expect(getByText('1')).toBeTruthy();
  });

  it('only marks completed steps on the pending-approval step, not every earlier step', () => {
    const { getByText, queryByText, ...query } = render(
      <OnboardingProgress currentStep="pending_approval" completedSteps={['profile', 'kyc_documents']} />
    );

    expect(checkIcons(query)).toBe(2);
    expect(queryByText('1')).toBeNull();
    expect(queryByText('2')).toBeTruthy();
    expect(queryByText('4')).toBeNull();
    expect(getByText('6')).toBeTruthy();
  });
});
