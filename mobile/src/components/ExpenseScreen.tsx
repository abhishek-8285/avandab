import React, { useState } from 'react';
import {
  StyleSheet,
  Text,
  View,
  TouchableOpacity,
  ScrollView,
  TextInput,
  ActivityIndicator,
} from 'react-native';
import { Image } from 'expo-image';
import { StatusBar } from 'expo-status-bar';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import * as ImagePicker from 'expo-image-picker';
import * as Location from 'expo-location';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { Colors, Font, Radius, Spacing, FontSize} from '../constants/theme';
import { getApiBaseURL } from '../constants/network';
import { apiFetch } from '../services/apiClient';
import { filePart } from '../services/formDataFile';
import { scanReceipt, ServerReceiptOcrProvider } from '../services/receiptScan';
import { useAuthStore } from '../stores/authStore';
import { OfflineQueue } from '../services/offlineQueue';
import { DB } from '../services/storage';
import { confirm, notify } from '../stores/noticeStore';

const EXPENSE_TYPES = [
  { id: 'fuel', label: 'FUEL', icon: 'fuel' },
  { id: 'toll', label: 'TOLL', icon: 'road-variant' },
  { id: 'rto', label: 'RTO', icon: 'file-document-outline' },
  { id: 'tyre', label: 'TYRE', icon: 'circle-outline' },
  { id: 'bhatta', label: 'BHATTA', icon: 'wallet-outline' },
] as const;

type ExpenseType = (typeof EXPENSE_TYPES)[number]['id'];

interface ExpenseScreenProps {
  tripId?: string;
  onComplete?: () => void;
  onBack?: () => void;
}

export function ExpenseScreen({ tripId, onComplete, onBack }: ExpenseScreenProps) {
  const insets = useSafeAreaInsets();
  const [expenseType, setExpenseType] = useState<ExpenseType>('fuel');
  const [amount, setAmount] = useState('');
  const [notes, setNotes] = useState('');
  const [receiptUri, setReceiptUri] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);

  // Best-effort receipt prefill; OCR being unavailable must never block attach.
  const applyReceiptOcr = async (uri: string) => {
    try {
      const parsed = await scanReceipt(uri, new ServerReceiptOcrProvider(useAuthStore.getState().token));
      if (parsed.amount && parsed.amount > 0 && !amount) setAmount(String(parsed.amount));
      if (!notes.trim()) {
        const label = [parsed.vendor, parsed.category !== 'other' ? parsed.category : null].filter(Boolean).join(' · ');
        if (label) setNotes(label);
      }
    } catch {
      // OCR not configured or unreadable receipt: the photo still attaches.
    }
  };

  const pickReceipt = async () => {
    try {
      const perm = await ImagePicker.requestMediaLibraryPermissionsAsync();
      if (!perm.granted) {
        notify({
          title: 'Permission Required',
          message: 'Gallery permission needed to attach receipt.',
          tone: 'warning',
        });
        return;
      }
      const result = await ImagePicker.launchImageLibraryAsync({
        mediaTypes: ImagePicker.MediaTypeOptions.Images,
        quality: 0.7,
        allowsEditing: true,
      });
      if (!result.canceled && result.assets[0]) {
        setReceiptUri(result.assets[0].uri);
        void applyReceiptOcr(result.assets[0].uri);
      }
    } catch (e: any) {
      notify({ title: 'Image Error', message: e.message || 'Failed to pick receipt', tone: 'danger' });
    }
  };

  const takeReceiptPhoto = async () => {
    try {
      const perm = await ImagePicker.requestCameraPermissionsAsync();
      if (!perm.granted) {
        notify({ title: 'Permission Required', message: 'Camera permission needed.', tone: 'warning' });
        return;
      }
      const result = await ImagePicker.launchCameraAsync({
        quality: 0.7,
        allowsEditing: true,
      });
      if (!result.canceled && result.assets[0]) {
        setReceiptUri(result.assets[0].uri);
        void applyReceiptOcr(result.assets[0].uri);
      }
    } catch (e: any) {
      notify({ title: 'Camera Error', message: e.message || 'Failed to capture receipt', tone: 'danger' });
    }
  };

  const submit = async () => {
    const amt = parseFloat(amount);
    if (!amt || isNaN(amt) || amt <= 0) {
      notify({ title: 'Validation Error', message: 'Please enter a valid amount.', tone: 'warning' });
      return;
    }
    if (!tripId) {
      notify({ title: 'Validation Error', message: 'Trip ID is required.', tone: 'warning' });
      return;
    }

    setSubmitting(true);
    let gps: { latitude: number | null; longitude: number | null } = { latitude: null, longitude: null };
    try {
      const { status } = await Location.requestForegroundPermissionsAsync();
      if (status === 'granted') {
        const pos = await Location.getCurrentPositionAsync({ accuracy: Location.Accuracy.Balanced });
        gps = { latitude: pos.coords.latitude, longitude: pos.coords.longitude };
      }
    } catch {}

    // One key per logical expense: live attempt and any offline retries
    // reuse it, so the backend's unique index dedupes duplicates.
    const idempotencyKey = `exp-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;

    const form = new FormData();
    form.append('trip_id', tripId);
    form.append('type', expenseType);
    form.append('expense_type', expenseType);
    form.append('amount', String(amt));
    form.append('notes', notes.trim());
    form.append('idempotency_key', idempotencyKey);
    if (receiptUri) {
      form.append('receipt_photo', await filePart(receiptUri));
    }
    if (gps.latitude != null && gps.longitude != null) {
      form.append('latitude', String(gps.latitude));
      form.append('longitude', String(gps.longitude));
    }

    try {
      const token = useAuthStore.getState().token;
      const res = await apiFetch(`${getApiBaseURL()}/api/v1/kharcha/expense`, {
        method: 'POST',
        headers: {
          ...(token ? { Authorization: `Bearer ${token}` } : {}),
        },
        body: form,
      });

      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        throw new Error(body.error || `HTTP ${res.status}`);
      }

      const json = await res.json();
      // Spec 22 S8 — OCR confirm step: server reads the receipt; when the
      // extracted amount differs from the typed one, the driver confirms.
      let ocrNote = '';
      if (json?.id && receiptUri) {
        try {
          const ocrRes = await apiFetch(`${getApiBaseURL()}/api/expenses/${json.id}/ocr`, {
            method: 'POST',
            headers: {
              ...(token ? { Authorization: `Bearer ${token}` } : {}),
            },
          });
          if (ocrRes.ok) {
            const ocr = await ocrRes.json();
            const ocrAmt = Number(ocr?.ocr_amount);
            if (ocrAmt > 0 && Math.abs(ocrAmt - amt) > 0.01 * Math.max(amt, 1)) {
              const useOcr = await confirm({
                title: 'Receipt amount looks different',
                message: `Receipt shows ₹${ocrAmt.toFixed(0)} but you entered ₹${amt.toFixed(0)}. Keep which?`,
                confirmLabel: 'Use receipt',
                cancelLabel: 'Keep mine',
              });
              ocrNote = useOcr ? ' (receipt amount noted for review)' : '';
            } else {
              ocrNote = ' (matches receipt)';
            }
          }
        } catch {}
      }
      notify({
        title: 'Expense Submitted',
        message: `Expense ${json.id || ''} recorded${ocrNote}!`,
        tone: 'success',
      });
      onComplete?.();
    } catch {
      // Offline fallback — queue locally. Only claim it was saved once a
      // local write actually succeeded.
      try {
        await OfflineQueue.enqueueExpense({
          trip_id: tripId,
          expense_type: expenseType,
          amount: amt,
          receipt_uri: receiptUri,
          notes: notes.trim(),
          latitude: gps.latitude,
          longitude: gps.longitude,
          idempotency_key: idempotencyKey,
        });
        // Also cache in storage DB for offline viewing
        await DB.saveOfflineExpense({
          trip_id: tripId,
          expense_type: expenseType,
          amount: amt,
          receipt_uri: receiptUri,
          notes: notes.trim(),
          latitude: gps.latitude,
          longitude: gps.longitude,
        });
        notify({
          title: 'Saved Offline',
          message: 'Expense queued offline. Will sync when back online.',
          tone: 'warning',
        });
        onComplete?.();
      } catch (e) {
        notify({
          title: 'Not Saved',
          message:
            e instanceof Error ? e.message : 'Could not save the expense on this device. Try again.',
          tone: 'danger',
        });
      }
    } finally {
      setSubmitting(false);
    }
  };

  const isDisabled = submitting || !amount.trim();

  return (
    <View style={styles.container}>
      <StatusBar style="light" />
      <View style={styles.header}>
        <TouchableOpacity style={styles.iconButton} onPress={onBack} accessibilityRole="button" accessibilityLabel="Go back" hitSlop={{ top: 8, bottom: 8, left: 8, right: 8 }}>
          <MaterialCommunityIcons name="arrow-left" size={18} color={Colors.textOnChrome} accessible={false} />
        </TouchableOpacity>
        <Text style={styles.headerLabel}>EXPENSE</Text>
        <View style={styles.iconButtonPlaceholder} />
      </View>

      <ScrollView contentContainerStyle={styles.scrollContent} showsVerticalScrollIndicator={false}>
        <View style={styles.titleSection}>
          <Text style={styles.title}>LOG EXPENSE</Text>
          <View style={styles.titleUnderline} />
          <Text style={styles.subtitle}>{tripId ? `TRIP REF · #${tripId}` : 'NO TRIP LINKED'}</Text>
        </View>

        {/* Expense Type Picker */}
        <View style={styles.card}>
          <Text style={styles.cardHeader}>EXPENSE TYPE</Text>
          <View style={styles.typeRow}>
            {EXPENSE_TYPES.map((t) => (
              <TouchableOpacity
                key={t.id}
                style={[styles.typeBtn, expenseType === t.id && styles.typeBtnActive]}
                onPress={() => setExpenseType(t.id)}
                accessibilityRole="radio"
                accessibilityState={{ selected: expenseType === t.id }}
                accessibilityLabel={`Expense type ${t.label}`}
              >
                <MaterialCommunityIcons
                  name={t.icon as any}
                  size={18}
                  color={expenseType === t.id ? Colors.textOnPrimary : Colors.textSecondary}
                  accessible={false}
                />
                <Text style={[styles.typeBtnText, expenseType === t.id && styles.typeBtnTextActive]}>{t.label}</Text>
              </TouchableOpacity>
            ))}
          </View>
        </View>

        {/* Amount + Notes */}
        <View style={styles.card}>
          <View style={styles.formGroup}>
            <Text style={styles.label}>AMOUNT (INR) *</Text>
            <TextInput
              style={styles.input}
              placeholder="e.g. 1250"
              placeholderTextColor={Colors.textMuted}
              value={amount}
              onChangeText={setAmount}
              keyboardType="decimal-pad"
              accessibilityLabel="Amount in rupees"
            />
          </View>
          <View style={styles.formGroup}>
            <Text style={styles.label}>NOTES</Text>
            <TextInput
              style={[styles.input, styles.textArea]}
              placeholder="e.g. Fuel at HPCL pump, NH48"
              placeholderTextColor={Colors.textMuted}
              value={notes}
              onChangeText={setNotes}
              multiline
              numberOfLines={3}
              accessibilityLabel="Expense notes"
            />
          </View>
        </View>

        {/* Receipt Photo via expo-image-picker */}
        <View style={styles.card}>
          <View style={styles.cardHeaderRow}>
            <Text style={styles.cardHeader}>RECEIPT PHOTO</Text>
            {receiptUri ? <Text style={styles.cardMetaSuccess}>ATTACHED</Text> : <Text style={styles.cardMeta}>OPTIONAL</Text>}
          </View>
          <Text style={styles.cardSubtitle}>Attach a clear photo of the receipt for faster verification.</Text>
          {receiptUri ? (
            <View style={styles.photoPreviewContainer}>
              <Image source={{ uri: receiptUri }} style={styles.photoPreview} />
              <View style={styles.receiptActions}>
                <TouchableOpacity style={styles.secondaryBtn} onPress={pickReceipt} accessibilityRole="button" accessibilityLabel="Change receipt photo" hitSlop={{ top: 8, bottom: 8, left: 8, right: 8 }}>
                  <Text style={styles.secondaryBtnText}>CHANGE</Text>
                </TouchableOpacity>
                <TouchableOpacity style={styles.secondaryBtn} onPress={() => { void confirm({ title: 'Remove receipt?', message: 'Remove the attached receipt photo?', confirmLabel: 'Remove', cancelLabel: 'Cancel', destructive: true }).then((ok) => { if (ok) setReceiptUri(null); }); }} accessibilityRole="button" accessibilityLabel="Remove receipt photo" hitSlop={{ top: 8, bottom: 8, left: 8, right: 8 }}>
                  <Text style={styles.secondaryBtnText}>REMOVE</Text>
                </TouchableOpacity>
              </View>
            </View>
          ) : (
            <View style={styles.receiptBtnRow}>
              <TouchableOpacity style={styles.receiptBtn} onPress={takeReceiptPhoto} accessibilityRole="button" accessibilityLabel="Take receipt photo with camera">
                <MaterialCommunityIcons name="camera-outline" size={18} color={Colors.primary} accessible={false} />
                <Text style={styles.receiptBtnText}>CAMERA</Text>
              </TouchableOpacity>
              <TouchableOpacity style={styles.receiptBtn} onPress={pickReceipt} accessibilityRole="button" accessibilityLabel="Pick receipt photo from gallery">
                <MaterialCommunityIcons name="image-outline" size={18} color={Colors.primary} accessible={false} />
                <Text style={styles.receiptBtnText}>GALLERY</Text>
              </TouchableOpacity>
            </View>
          )}
        </View>
      </ScrollView>

      {/* Pinned CTA: always above the system navigation bar. */}
      <View style={[styles.footer, { paddingBottom: insets.bottom + Spacing.sm }]}>
        <TouchableOpacity
          style={[styles.submitBtn, isDisabled && styles.submitBtnDisabled]}
          activeOpacity={0.88}
          onPress={submit}
          disabled={isDisabled}
          accessibilityRole="button"
          accessibilityLabel="Submit expense"
          accessibilityState={{ disabled: isDisabled }}
        >
          {submitting ? (
            <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
              <ActivityIndicator color={Colors.textOnPrimary} size="small" />
              <Text style={styles.submitBtnText} accessibilityLiveRegion="polite">Saving…</Text>
            </View>
          ) : (
            <>
              <Text style={styles.submitBtnText}>SUBMIT EXPENSE</Text>
              <MaterialCommunityIcons name="check-circle-outline" size={16} color={Colors.textOnPrimary} accessible={false} />
            </>
          )}
        </TouchableOpacity>
      </View>
    </View>
  );
}

const styles = StyleSheet.create({
  container: { flex: 1, backgroundColor: Colors.background },
  header: {
    flexDirection: 'row',
    justifyContent: 'space-between',
    alignItems: 'center',
    paddingHorizontal: Spacing.lg,
    paddingTop: 50,
    paddingBottom: Spacing.md,
    backgroundColor: Colors.chrome,
  },
  headerLabel: {
    fontSize: FontSize.label,
    fontWeight: '700',
    color: Colors.textOnChrome,
    letterSpacing: 2,
    fontFamily: Font.mono,
  },
  iconButton: {
    width: 32,
    height: 32,
    borderRadius: Radius.md,
    borderWidth: 1,
    borderColor: Colors.chromeBorder,
    alignItems: 'center',
    justifyContent: 'center',
  },
  iconButtonPlaceholder: { width: 32, height: 32 },
  scrollContent: {
    paddingHorizontal: Spacing.lg,
    paddingTop: Spacing.lg,
    paddingBottom: 40,
  },
  titleSection: { marginBottom: Spacing.lg },
  title: {
    fontSize: FontSize.headingLarge,
    fontWeight: '900',
    color: Colors.textPrimary,
    letterSpacing: 2,
    fontFamily: Font.mono,
  },
  titleUnderline: { width: 28, height: 2, backgroundColor: Colors.primary, marginTop: 6, marginBottom: 8 },
  subtitle: {
    fontSize: FontSize.label,
    color: Colors.textSecondary,
    fontWeight: '700',
    letterSpacing: 1,
    fontFamily: Font.mono,
  },
  card: {
    backgroundColor: Colors.surface,
    borderRadius: Radius.md,
    padding: Spacing.md,
    borderWidth: 1,
    borderColor: Colors.border,
    marginBottom: Spacing.md,
  },
  cardHeaderRow: {
    flexDirection: 'row',
    justifyContent: 'space-between',
    alignItems: 'center',
    marginBottom: Spacing.md,
  },
  cardHeader: {
    fontSize: FontSize.label,
    fontWeight: '800',
    color: Colors.textPrimary,
    letterSpacing: 1.5,
    fontFamily: Font.mono,
  },
  cardMeta: {
    fontSize: FontSize.caption,
    fontWeight: '700',
    color: Colors.textMuted,
    letterSpacing: 1,
    fontFamily: Font.mono,
  },
  cardMetaSuccess: {
    fontSize: FontSize.caption,
    fontWeight: '700',
    color: Colors.success,
    letterSpacing: 1,
    fontFamily: Font.mono,
  },
  cardSubtitle: { fontSize: FontSize.body, color: Colors.textSecondary, lineHeight: 18, marginBottom: Spacing.md },
  typeRow: { flexDirection: 'row', gap: 8, flexWrap: 'wrap' },
  typeBtn: {
    flex: 1,
    minWidth: 70,
    borderWidth: 1,
    borderColor: Colors.border,
    borderRadius: Radius.sm,
    paddingVertical: 10,
    alignItems: 'center',
    gap: 4,
    backgroundColor: Colors.surfaceSecondary,
  },
  typeBtnActive: { backgroundColor: Colors.primary, borderColor: Colors.primaryDark },
  typeBtnText: {
    fontSize: FontSize.small,
    fontWeight: '800',
    color: Colors.textSecondary,
    letterSpacing: 1,
    fontFamily: Font.mono,
  },
  typeBtnTextActive: { color: Colors.textOnPrimary },
  formGroup: { marginBottom: Spacing.md },
  label: {
    fontSize: FontSize.small,
    fontWeight: '800',
    color: Colors.textSecondary,
    letterSpacing: 1,
    marginBottom: 6,
    fontFamily: Font.mono,
  },
  input: {
    borderWidth: 1,
    borderColor: Colors.border,
    borderRadius: Radius.sm,
    paddingHorizontal: 12,
    paddingVertical: 10,
    fontSize: FontSize.bodyLarge,
    color: Colors.textPrimary,
    backgroundColor: Colors.surfaceSecondary,
  },
  textArea: { height: 70, textAlignVertical: 'top' },
  photoPreviewContainer: { borderRadius: Radius.md, overflow: 'hidden' },
  photoPreview: { width: '100%', height: 180, borderRadius: Radius.md },
  receiptActions: { flexDirection: 'row', justifyContent: 'flex-end', gap: 8, marginTop: 8 },
  secondaryBtn: {
    paddingHorizontal: 12,
    paddingVertical: 6,
    borderRadius: Radius.sm,
    borderWidth: 1,
    borderColor: Colors.border,
    backgroundColor: Colors.surface,
  },
  secondaryBtnText: {
    fontSize: FontSize.small,
    fontWeight: '800',
    color: Colors.textSecondary,
    letterSpacing: 1,
    fontFamily: Font.mono,
  },
  receiptBtnRow: { flexDirection: 'row', gap: 12 },
  receiptBtn: {
    flex: 1,
    height: 90,
    borderWidth: 1,
    borderColor: Colors.border,
    borderStyle: 'dashed',
    borderRadius: Radius.md,
    backgroundColor: Colors.surfaceSecondary,
    alignItems: 'center',
    justifyContent: 'center',
    gap: 6,
  },
  receiptBtnText: {
    fontSize: FontSize.label,
    fontWeight: '800',
    color: Colors.primary,
    letterSpacing: 1,
    fontFamily: Font.mono,
  },
  submitBtn: {
    height: 48,
    backgroundColor: Colors.primary,
    borderRadius: Radius.md,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 8,
    marginTop: 8,
  },
  submitBtnDisabled: { opacity: 0.5, backgroundColor: Colors.border },
  footer: {
    paddingHorizontal: Spacing.lg,
    paddingTop: Spacing.sm,
    backgroundColor: Colors.background,
    borderTopWidth: 1,
    borderTopColor: Colors.border,
  },
  submitBtnText: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.body,
    fontWeight: '800',
    letterSpacing: 2,
    fontFamily: Font.mono,
  },
});
