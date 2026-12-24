import React, { useState } from 'react';
import { Colors, FontSize} from '../../../constants/theme';
import {
  View,
  Text,
  ScrollView,
  StyleSheet,
  ActivityIndicator,
  SafeAreaView,
  StatusBar,
} from 'react-native';
import { useDriverOnboarding } from '../hooks/useDriverOnboarding';
import { OnboardingProgress } from '../components/OnboardingProgress';
import { ProfileStep } from '../components/ProfileStep';
import { OwnershipStep } from '../components/OwnershipStep';
import { VehicleBindingStep } from '../components/VehicleBindingStep';
import { KycDocumentsStep } from '../components/KycDocumentsStep';
import { BankDetailsStep } from '../components/BankDetailsStep';
import { PendingApprovalStep } from '../components/PendingApprovalStep';
import { OnboardingStepName, OwnershipType, ProfileFormData } from '../types/onboarding';
import { notify } from '../../../stores/noticeStore';

interface Props {
  token?: string;
  user?: { name?: string; phone?: string; email?: string };
  onComplete: () => void;
}

export const DriverOnboardingScreen: React.FC<Props> = ({ token, user, onComplete }) => {
  const {
    state,
    loading,
    submitting,
    error,
    refresh,
    submitLicense,
    submitVehicleClaim,
    submitPayoutAccount,
    submitForVerification,
  } = useDriverOnboarding(token);

  const [activeStep, setActiveStep] = useState<OnboardingStepName>('profile');
  const [ownershipType, setOwnershipType] = useState<OwnershipType>('owner_operator');
  // Kept so going back to the profile step preserves edits and the payload is
  // not silently dropped (no profile-update API is wired yet).
  const [profileData, setProfileData] = useState<ProfileFormData | null>(null);

  // Hydrate activeStep from remote backend state (render-phase adjustment:
  // derived state, not an effect — avoids cascading renders).
  const [prevStepKey, setPrevStepKey] = useState<string | null>(null);
  const stepKey = state ? `${state.current_step}|${state.overall_status}` : null;
  if (stepKey !== null && stepKey !== prevStepKey) {
    setPrevStepKey(stepKey);
    if (state!.overall_status === 'submitted' || state!.overall_status === 'approved') {
      setActiveStep('pending_approval');
    } else if (state!.current_step) {
      setActiveStep(state!.current_step);
    }
  }

  if (loading) {
    return (
      <SafeAreaView style={styles.loadingContainer}>
        <ActivityIndicator size="large" color={Colors.onboardingBtn} />
        <Text style={styles.loadingText}>Syncing onboarding state with Avandab...</Text>
      </SafeAreaView>
    );
  }

  return (
    <SafeAreaView style={styles.safeArea}>
      <StatusBar barStyle="light-content" backgroundColor={Colors.onboardingInk} />
      
      <View style={styles.header}>
        <Text style={styles.headerTitle}>Driver Onboarding</Text>
        <Text style={styles.headerBadge}>AVANDAB FLEET</Text>
      </View>

      <OnboardingProgress
        currentStep={activeStep}
        completedSteps={state?.completed_steps || []}
      />

      <ScrollView contentContainerStyle={styles.scrollContent}>
        {error && (
          <View style={styles.errorCard}>
            <Text style={styles.errorTitle}>Connection Note</Text>
            <Text style={styles.errorText}>{error}</Text>
          </View>
        )}

        {activeStep === 'profile' && (
          <ProfileStep
            initialData={{
              name: profileData?.name ?? user?.name ?? '',
              phone: profileData?.phone ?? user?.phone ?? '',
              email: profileData?.email ?? user?.email ?? '',
            }}
            onNext={(data) => {
              setProfileData(data);
              setActiveStep('ownership_choice');
            }}
          />
        )}

        {activeStep === 'ownership_choice' && (
          <OwnershipStep
            onSelect={(type) => {
              setOwnershipType(type);
              setActiveStep('vehicle_binding');
            }}
          />
        )}

        {activeStep === 'vehicle_binding' && (
          <VehicleBindingStep
            ownershipType={ownershipType}
            onNext={async (data) => {
              try {
                if (data.ownershipType === 'owner_operator') {
                  await submitVehicleClaim(data);
                }
                setActiveStep('kyc_documents');
              } catch (err: any) {
                notify({ title: 'Submission Error', message: err.message, tone: 'danger' });
              }
            }}
            onBack={() => setActiveStep('ownership_choice')}
          />
        )}

        {activeStep === 'kyc_documents' && (
          <KycDocumentsStep
            onNext={async (data) => {
              try {
                await submitLicense(data);
                setActiveStep('bank_details');
              } catch (err: any) {
                notify({ title: 'License Error', message: err.message, tone: 'danger' });
              }
            }}
            onBack={() => setActiveStep('vehicle_binding')}
          />
        )}

        {activeStep === 'bank_details' && (
          <BankDetailsStep
            onNext={async (data) => {
              try {
                await submitPayoutAccount(data);
                setActiveStep('pending_approval');
              } catch (err: any) {
                notify({ title: 'Payout Error', message: err.message, tone: 'danger' });
              }
            }}
            onBack={() => setActiveStep('kyc_documents')}
          />
        )}

        {activeStep === 'pending_approval' && (
          <PendingApprovalStep
            state={state}
            submitting={submitting}
            onRefresh={refresh}
            onSubmitForVerification={async () => {
              try {
                await submitForVerification();
                notify({ title: 'Application Submitted', message: 'Your documents have been submitted for operational verification.', tone: 'success' });
              } catch (err: any) {
                notify({ title: 'Error', message: err.message, tone: 'danger' });
              }
            }}
            onEditStep={(step) => setActiveStep(step as OnboardingStepName)}
            onEnterFleet={onComplete}
          />
        )}
      </ScrollView>
    </SafeAreaView>
  );
};

const styles = StyleSheet.create({
  safeArea: {
    flex: 1,
    backgroundColor: Colors.onboardingInk,
  },
  loadingContainer: {
    flex: 1,
    backgroundColor: Colors.onboardingInk,
    alignItems: 'center',
    justifyContent: 'center',
  },
  loadingText: {
    color: Colors.modalSub,
    marginTop: 12,
    fontSize: FontSize.title,
  },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 20,
    paddingVertical: 14,
    backgroundColor: Colors.mapDark,
    borderBottomWidth: 1,
    borderBottomColor: Colors.modalBg,
  },
  headerTitle: {
    color: Colors.textSecondary,
    fontSize: FontSize.headingLarge,
    fontWeight: '800',
    letterSpacing: 0.5,
  },
  headerBadge: {
    color: Colors.onboardingBorder,
    fontSize: FontSize.small,
    fontWeight: '800',
    letterSpacing: 1,
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: 6,
    backgroundColor: Colors.onboardingBg,
  },
  scrollContent: {
    padding: 16,
    paddingBottom: 40,
  },
  errorCard: {
    backgroundColor: Colors.onboardingErrBg,
    borderColor: Colors.danger,
    borderWidth: 1,
    borderRadius: 12,
    padding: 12,
    marginBottom: 16,
  },
  errorTitle: {
    color: Colors.danger,
    fontWeight: '700',
    fontSize: FontSize.bodyLarge,
    marginBottom: 2,
  },
  errorText: {
    color: Colors.dangerSoft,
    fontSize: FontSize.body,
  },
});
