import React from 'react';
import { ScrollView, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { SafeAreaView, useSafeAreaInsets } from 'react-native-safe-area-context';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { Colors, FontSize, Radius, Spacing } from '../../../constants/theme';
import { t } from '../../../i18n';
import { useLanguageStore } from '../../../stores/languageStore';
import { useAuthStore } from '../../../stores/authStore';
import { notify } from '../../../stores/noticeStore';
import { DocumentUploadCard } from '../components/DocumentUploadCard';
import { useDocumentUpload } from '../hooks/useDocumentUpload';
import { DocumentCategory, DocumentUploadTask } from '../types/document';

const CATEGORIES: { category: DocumentCategory; title: string; description: string }[] = [
  { category: 'dl_front', title: 'Driving Licence (Front)', description: 'Clear photo of the front side' },
  { category: 'dl_back', title: 'Driving Licence (Back)', description: 'Clear photo of the back side' },
  { category: 'aadhaar_front', title: 'Aadhaar (Front)', description: 'Front side, all details readable' },
  { category: 'aadhaar_back', title: 'Aadhaar (Back)', description: 'Back side, all details readable' },
  { category: 'pan_card', title: 'PAN Card', description: 'Full card, no glare' },
  { category: 'profile_photo', title: 'Profile Photo', description: 'Recent passport-style photo' },
  { category: 'vehicle_rc', title: 'Vehicle RC', description: 'Registration certificate' },
  { category: 'vehicle_insurance', title: 'Vehicle Insurance', description: 'Current policy, all pages' },
  { category: 'vehicle_fitness', title: 'Fitness Certificate', description: 'Valid fitness certificate' },
  { category: 'vehicle_permit', title: 'Vehicle Permit', description: 'Valid permit' },
  { category: 'vehicle_puc', title: 'PUC Certificate', description: 'Pollution under control certificate' },
];

/** Newest upload task per category; the card shows the latest attempt only. */
export function latestTaskForCategory(
  tasks: DocumentUploadTask[],
  category: DocumentCategory
): DocumentUploadTask | undefined {
  return tasks
    .filter((task) => task.documentCategory === category)
    .sort((a, b) => b.updatedAt - a.updatedAt)[0];
}

export function DocumentVaultScreen({ onBack }: { onBack: () => void }) {
  const insets = useSafeAreaInsets();
  const locale = useLanguageStore((s) => s.locale);
  const token = useAuthStore((s) => s.token);
  const { tasks, busy, initiateUpload } = useDocumentUpload(token ?? undefined);

  const handleCapture = async (category: DocumentCategory, source: 'camera' | 'gallery') => {
    try {
      await initiateUpload(category, source);
    } catch (err) {
      notify({
        title: t('docs.upload_failed', 'Upload failed', locale),
        message: err instanceof Error ? err.message : t('common.retry', 'Retry', locale),
        tone: 'danger',
      });
    }
  };

  return (
    <SafeAreaView style={styles.container} edges={['top', 'left', 'right']}>
      <View style={styles.header}>
        <TouchableOpacity
          accessibilityRole="button"
          accessibilityLabel={t('common.back', 'Back', locale)}
          onPress={onBack}
          hitSlop={{ top: 10, bottom: 10, left: 10, right: 10 }}
        >
          <MaterialCommunityIcons name="arrow-left" size={22} color={Colors.textPrimary} />
        </TouchableOpacity>
        <Text style={styles.headerTitle}>{t('docs.vault_title', 'Document Vault', locale)}</Text>
        <View style={styles.headerSpacer} />
      </View>
      <ScrollView contentContainerStyle={[styles.content, { paddingBottom: insets.bottom + Spacing.lg }]}>
        <Text style={styles.intro}>
          {t(
            'docs.vault_intro',
            'Upload clear photos. Files are encrypted on the device and uploaded when you are online.',
            locale
          )}
        </Text>
        {CATEGORIES.map((item) => (
          <DocumentUploadCard
            key={item.category}
            category={item.category}
            title={t(`docs.upload.${item.category}`, item.title, locale)}
            description={item.description}
            task={latestTaskForCategory(tasks, item.category)}
            isBusy={busy}
            onCapture={(source) => void handleCapture(item.category, source)}
          />
        ))}
      </ScrollView>
    </SafeAreaView>
  );
}

const styles = StyleSheet.create({
  container: { flex: 1, backgroundColor: Colors.background },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: Spacing.lg,
    paddingVertical: Spacing.md,
    borderBottomWidth: 1,
    borderBottomColor: Colors.border,
  },
  headerTitle: { fontSize: FontSize.title, fontWeight: '800', color: Colors.textPrimary },
  headerSpacer: { width: 22 },
  content: { padding: Spacing.lg, gap: Spacing.sm },
  intro: {
    fontSize: FontSize.body,
    color: Colors.textSecondary,
    lineHeight: 18,
    backgroundColor: Colors.surface,
    borderWidth: 1,
    borderColor: Colors.border,
    borderRadius: Radius.md,
    padding: Spacing.md,
    marginBottom: Spacing.sm,
  },
});
