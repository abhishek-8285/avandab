import React, { useEffect, useState } from 'react';
import {
  ActivityIndicator,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  TouchableOpacity,
  View,
} from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { Colors, FontSize, Radius, Spacing } from '../constants/theme';
import { getApiBaseURL } from '../constants/network';
import { apiFetch } from '../services/apiClient';
import { useAuthStore } from '../stores/authStore';
import { useLanguageStore } from '../stores/languageStore';
import { notify } from '../stores/noticeStore';
import { t } from '../i18n';

// Driver list API returns snake_case keys (see contact application DTO).
export interface SupportTicket {
  ticket?: string;
  subject?: string;
  category?: string;
  message?: string;
  status?: string;
  created_at?: string;
  acknowledged_at?: string;
}

const CATEGORIES = [
  { id: 'general', label: 'General' },
  { id: 'payment', label: 'Payment' },
  { id: 'trip', label: 'Trip' },
  { id: 'documents', label: 'Documents' },
  { id: 'app', label: 'App issue' },
];

const STATUS_COLOR: Record<string, string> = {
  pending: Colors.warningText,
  in_progress: Colors.info,
  resolved: Colors.success,
  closed: Colors.textMuted,
};

async function fetchTickets(token: string): Promise<SupportTicket[]> {
  const res = await apiFetch(`${getApiBaseURL()}/api/v1/drivers/me/support/tickets`, {
    headers: { Authorization: `Bearer ${token}` },
  });
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  const json = await res.json();
  return Array.isArray(json.tickets) ? json.tickets : [];
}

export function SupportScreen({ onBack }: { onBack: () => void }) {
  const locale = useLanguageStore((s) => s.locale);
  const token = useAuthStore((s) => s.token);
  const [tickets, setTickets] = useState<SupportTicket[]>([]);
  const [loading, setLoading] = useState(true);
  const [subject, setSubject] = useState('');
  const [category, setCategory] = useState('general');
  const [message, setMessage] = useState('');
  const [submitting, setSubmitting] = useState(false);

  useEffect(() => {
    if (!token) return;
    let alive = true;
    fetchTickets(token)
      .then((list) => {
        if (alive) setTickets(list);
      })
      .catch(() => {
        // Offline: keep the last known list.
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [token]);

  const submit = async () => {
    if (!subject.trim() || !message.trim()) {
      notify({
        title: t('support.missing_title', 'Missing details', locale),
        message: t('support.missing_body', 'Add a subject and a message.', locale),
        tone: 'warning',
      });
      return;
    }
    if (!token) return;

    setSubmitting(true);
    try {
      const res = await apiFetch(`${getApiBaseURL()}/api/v1/drivers/me/support/tickets`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
        body: JSON.stringify({ subject: subject.trim(), category, message: message.trim() }),
      });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const json = await res.json();
      setSubject('');
      setMessage('');
      setCategory('general');
      notify({
        title: t('support.submitted_title', 'Request submitted', locale),
        message: json.ticket ? `${t('support.ticket', 'Ticket', locale)} ${json.ticket}` : '',
        tone: 'success',
      });
      setTickets(await fetchTickets(token));
    } catch (e) {
      notify({
        title: t('support.failed_title', 'Could not submit', locale),
        message: e instanceof Error ? e.message : t('common.retry', 'Try again', locale),
        tone: 'danger',
      });
    } finally {
      setSubmitting(false);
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
        <Text style={styles.headerTitle}>{t('support.title', 'Help & Support', locale)}</Text>
        <View style={styles.headerSpacer} />
      </View>

      <ScrollView contentContainerStyle={styles.content} keyboardShouldPersistTaps="handled">
        <View style={styles.card}>
          <Text style={styles.cardTitle}>{t('support.new_request', 'NEW REQUEST', locale)}</Text>
          <Text style={styles.label}>{t('support.subject', 'SUBJECT', locale)}</Text>
          <TextInput
            style={styles.input}
            value={subject}
            onChangeText={setSubject}
            placeholder={t('support.subject_ph', 'e.g. Settlement not received', locale)}
            placeholderTextColor={Colors.textMuted}
            accessibilityLabel={t('support.subject', 'SUBJECT', locale)}
            maxLength={120}
          />
          <Text style={styles.label}>{t('support.category', 'CATEGORY', locale)}</Text>
          <View style={styles.chipRow}>
            {CATEGORIES.map((c) => (
              <TouchableOpacity
                key={c.id}
                style={[styles.chip, category === c.id && styles.chipActive]}
                onPress={() => setCategory(c.id)}
                accessibilityRole="radio"
                accessibilityState={{ selected: category === c.id }}
                accessibilityLabel={c.label}
              >
                <Text style={[styles.chipText, category === c.id && styles.chipTextActive]}>{c.label}</Text>
              </TouchableOpacity>
            ))}
          </View>
          <Text style={styles.label}>{t('support.message', 'MESSAGE', locale)}</Text>
          <TextInput
            style={[styles.input, styles.messageInput]}
            value={message}
            onChangeText={setMessage}
            placeholder={t('support.message_ph', 'Describe what happened, with trip or payment reference if any.', locale)}
            placeholderTextColor={Colors.textMuted}
            accessibilityLabel={t('support.message', 'MESSAGE', locale)}
            multiline
            maxLength={2000}
          />
          <TouchableOpacity
            style={[styles.submitBtn, submitting && styles.submitBtnDisabled]}
            onPress={submit}
            disabled={submitting}
            accessibilityRole="button"
            accessibilityState={{ disabled: submitting, busy: submitting }}
            accessibilityLabel={t('support.submit_a11y', 'Submit request', locale)}
          >
            {submitting ? (
              <ActivityIndicator color={Colors.textOnPrimary} size="small" />
            ) : (
              <>
                <Text style={styles.submitBtnText}>{t('support.submit', 'SUBMIT REQUEST', locale)}</Text>
                <MaterialCommunityIcons name="send" size={16} color={Colors.textOnPrimary} accessible={false} />
              </>
            )}
          </TouchableOpacity>
        </View>

        <Text style={styles.sectionTitle}>{t('support.my_tickets', 'MY REQUESTS', locale)}</Text>
        {loading ? (
          <ActivityIndicator color={Colors.primary} style={styles.loader} />
        ) : tickets.length === 0 ? (
          <View style={styles.emptyCard}>
            <MaterialCommunityIcons name="ticket-outline" size={28} color={Colors.textMuted} accessible={false} />
            <Text style={styles.emptyText}>{t('support.empty', 'No requests yet.', locale)}</Text>
          </View>
        ) : (
          tickets.map((ticket, idx) => (
            <View key={ticket.ticket || idx} style={styles.ticketCard}>
              <View style={styles.ticketTopRow}>
                <Text style={styles.ticketSubject} numberOfLines={1}>
                  {ticket.subject || '—'}
                </Text>
                <Text style={[styles.ticketStatus, { color: STATUS_COLOR[ticket.status || ''] || Colors.textMuted }]}>
                  {(ticket.status || 'pending').replace('_', ' ').toUpperCase()}
                </Text>
              </View>
              <Text style={styles.ticketMeta} numberOfLines={1}>
                {ticket.ticket || ''} · {(ticket.created_at || '').slice(0, 16)}
              </Text>
              {ticket.message ? (
                <Text style={styles.ticketMessage} numberOfLines={2}>
                  {ticket.message}
                </Text>
              ) : null}
            </View>
          ))
        )}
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
  headerTitle: { fontSize: FontSize.heading, fontWeight: '800', color: Colors.textPrimary },
  headerSpacer: { width: 22 },
  content: { padding: Spacing.lg, gap: Spacing.md, paddingBottom: Spacing.lg + 48 },
  card: {
    backgroundColor: Colors.surface,
    borderRadius: Radius.lg,
    borderWidth: 1,
    borderColor: Colors.border,
    padding: Spacing.lg,
  },
  cardTitle: {
    fontSize: FontSize.label,
    fontWeight: '800',
    color: Colors.textPrimary,
    letterSpacing: 1.5,
    marginBottom: Spacing.md,
  },
  label: {
    fontSize: FontSize.small,
    fontWeight: '700',
    color: Colors.textSecondary,
    letterSpacing: 1,
    marginBottom: 6,
  },
  input: {
    backgroundColor: Colors.surfaceSecondary,
    borderWidth: 1,
    borderColor: Colors.border,
    borderRadius: Radius.md,
    paddingHorizontal: Spacing.md,
    paddingVertical: 10,
    fontSize: FontSize.bodyLarge,
    color: Colors.textPrimary,
    marginBottom: Spacing.md,
  },
  messageInput: { minHeight: 80, textAlignVertical: 'top' },
  chipRow: { flexDirection: 'row', flexWrap: 'wrap', gap: 8, marginBottom: Spacing.md },
  chip: {
    paddingHorizontal: 10,
    paddingVertical: 6,
    borderRadius: Radius.full,
    borderWidth: 1,
    borderColor: Colors.border,
    backgroundColor: Colors.surfaceSecondary,
  },
  chipActive: { backgroundColor: Colors.primary, borderColor: Colors.primary },
  chipText: { fontSize: FontSize.label, fontWeight: '700', color: Colors.textSecondary },
  chipTextActive: { color: Colors.textOnPrimary },
  submitBtn: {
    height: 46,
    borderRadius: Radius.md,
    backgroundColor: Colors.primary,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 8,
  },
  submitBtnDisabled: { opacity: 0.6 },
  submitBtnText: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.body,
    fontWeight: '800',
    letterSpacing: 1.5,
  },
  sectionTitle: {
    fontSize: FontSize.label,
    fontWeight: '800',
    color: Colors.textSecondary,
    letterSpacing: 1.5,
    marginTop: Spacing.sm,
  },
  loader: { marginTop: Spacing.lg },
  emptyCard: {
    alignItems: 'center',
    gap: 8,
    padding: Spacing.xl,
    backgroundColor: Colors.surface,
    borderRadius: Radius.lg,
    borderWidth: 1,
    borderColor: Colors.border,
  },
  emptyText: { fontSize: FontSize.body, color: Colors.textMuted },
  ticketCard: {
    backgroundColor: Colors.surface,
    borderRadius: Radius.md,
    borderWidth: 1,
    borderColor: Colors.border,
    padding: Spacing.md,
    gap: 2,
  },
  ticketTopRow: { flexDirection: 'row', justifyContent: 'space-between', gap: 8 },
  ticketSubject: { flex: 1, fontSize: FontSize.title, fontWeight: '700', color: Colors.textPrimary },
  ticketStatus: { fontSize: FontSize.small, fontWeight: '800', letterSpacing: 0.5 },
  ticketMeta: { fontSize: FontSize.small, color: Colors.textMuted },
  ticketMessage: { fontSize: FontSize.body, color: Colors.textSecondary, marginTop: 2 },
});
