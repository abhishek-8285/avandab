import React, { useEffect } from 'react';
import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { Colors, FontSize, Radius, Shadows, Spacing } from '../../constants/theme';
import { NoticeTone, useNoticeStore } from '../../stores/noticeStore';

const AUTO_DISMISS_MS = 4000;

const TONE: Record<NoticeTone, { accent: string; bg: string; icon: string }> = {
  success: { accent: Colors.success, bg: Colors.successBg, icon: 'check-circle-outline' },
  warning: { accent: Colors.warning, bg: Colors.warningBg, icon: 'alert-outline' },
  danger: { accent: Colors.danger, bg: Colors.dangerBg, icon: 'close-circle-outline' },
  info: { accent: Colors.info, bg: Colors.infoBg, icon: 'information-outline' },
};

/**
 * Single branded overlay for in-app notices: a dismissible toast for
 * `notify(...)` and a card dialog for `confirm(...)`. Mount once at app root.
 */
export function NoticeHost() {
  const insets = useSafeAreaInsets();
  const notice = useNoticeStore((s) => s.notices[0]);
  const confirmRequest = useNoticeStore((s) => s.confirms[0]);
  const dismissNotice = useNoticeStore((s) => s.dismissNotice);
  const resolveConfirm = useNoticeStore((s) => s.resolveConfirm);

  useEffect(() => {
    if (!notice) return;
    const timer = setTimeout(dismissNotice, AUTO_DISMISS_MS);
    return () => clearTimeout(timer);
  }, [notice, dismissNotice]);

  const tone = notice ? TONE[notice.tone] : null;

  return (
    <>
      {notice && tone ? (
        <View pointerEvents="box-none" style={[styles.toastLayer, { top: insets.top + Spacing.sm }]}>
          <View
            style={[styles.toast, { borderLeftColor: tone.accent }]}
            accessibilityRole="alert"
            accessibilityLiveRegion="polite"
          >
            <View style={[styles.toastIcon, { backgroundColor: tone.bg }]}>
              <MaterialCommunityIcons
                name={tone.icon as any}
                size={18}
                color={tone.accent}
                accessible={false}
              />
            </View>
            <View style={styles.toastBody}>
              <Text style={styles.toastTitle}>{notice.title}</Text>
              {notice.message ? <Text style={styles.toastMessage}>{notice.message}</Text> : null}
            </View>
            <TouchableOpacity
              onPress={dismissNotice}
              accessibilityRole="button"
              accessibilityLabel="Dismiss notification"
              hitSlop={{ top: 10, bottom: 10, left: 10, right: 10 }}
            >
              <MaterialCommunityIcons name="close" size={16} color={Colors.textMuted} accessible={false} />
            </TouchableOpacity>
          </View>
        </View>
      ) : null}

      {confirmRequest ? (
        <View
          style={[
            styles.dialogLayer,
            { paddingTop: insets.top + Spacing.xl, paddingBottom: insets.bottom + Spacing.xl },
          ]}
        >
          <View style={styles.dialogCard} accessibilityViewIsModal>
            <Text style={styles.dialogTitle} accessibilityRole="header">
              {confirmRequest.title}
            </Text>
            {confirmRequest.message ? (
              <Text style={styles.dialogMessage}>{confirmRequest.message}</Text>
            ) : null}
            <View style={styles.dialogActions}>
              <TouchableOpacity
                style={styles.cancelBtn}
                onPress={() => resolveConfirm(false)}
                accessibilityRole="button"
                accessibilityLabel={confirmRequest.cancelLabel}
                hitSlop={{ top: 6, bottom: 6, left: 6, right: 6 }}
              >
                <Text style={styles.cancelBtnText}>{confirmRequest.cancelLabel}</Text>
              </TouchableOpacity>
              <TouchableOpacity
                style={[
                  styles.confirmBtn,
                  confirmRequest.destructive && styles.confirmBtnDestructive,
                ]}
                onPress={() => resolveConfirm(true)}
                accessibilityRole="button"
                accessibilityLabel={confirmRequest.confirmLabel}
                hitSlop={{ top: 6, bottom: 6, left: 6, right: 6 }}
              >
                <Text style={styles.confirmBtnText}>{confirmRequest.confirmLabel}</Text>
              </TouchableOpacity>
            </View>
          </View>
        </View>
      ) : null}
    </>
  );
}

const styles = StyleSheet.create({
  toastLayer: {
    position: 'absolute',
    left: 0,
    right: 0,
    paddingHorizontal: Spacing.lg,
    zIndex: 1000,
    elevation: 20,
  },
  toast: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: Spacing.md,
    backgroundColor: Colors.surface,
    borderRadius: Radius.md,
    borderLeftWidth: 4,
    paddingVertical: Spacing.md,
    paddingHorizontal: Spacing.md,
    ...Shadows.modal,
  },
  toastIcon: {
    width: 32,
    height: 32,
    borderRadius: Radius.full,
    alignItems: 'center',
    justifyContent: 'center',
  },
  toastBody: { flex: 1 },
  toastTitle: {
    fontSize: FontSize.title,
    fontWeight: '800',
    color: Colors.textPrimary,
  },
  toastMessage: {
    fontSize: FontSize.body,
    color: Colors.textSecondary,
    marginTop: 2,
    lineHeight: 17,
  },
  dialogLayer: {
    position: 'absolute',
    top: 0,
    left: 0,
    right: 0,
    bottom: 0,
    backgroundColor: Colors.overlayDim,
    justifyContent: 'center',
    paddingHorizontal: Spacing.xl,
    zIndex: 1100,
    elevation: 30,
  },
  dialogCard: {
    backgroundColor: Colors.surface,
    borderRadius: Radius.xl,
    padding: Spacing.xl,
    gap: Spacing.sm,
    ...Shadows.modal,
  },
  dialogTitle: {
    fontSize: FontSize.heading,
    fontWeight: '800',
    color: Colors.textPrimary,
  },
  dialogMessage: {
    fontSize: FontSize.bodyLarge,
    color: Colors.textSecondary,
    lineHeight: 20,
  },
  dialogActions: {
    flexDirection: 'row',
    justifyContent: 'flex-end',
    gap: Spacing.md,
    marginTop: Spacing.md,
  },
  cancelBtn: {
    minHeight: 44,
    paddingHorizontal: Spacing.lg,
    borderRadius: Radius.md,
    borderWidth: 1,
    borderColor: Colors.border,
    backgroundColor: Colors.surfaceSecondary,
    alignItems: 'center',
    justifyContent: 'center',
  },
  cancelBtnText: {
    fontSize: FontSize.label,
    fontWeight: '800',
    color: Colors.textSecondary,
    letterSpacing: 1,
  },
  confirmBtn: {
    minHeight: 44,
    paddingHorizontal: Spacing.lg,
    borderRadius: Radius.md,
    backgroundColor: Colors.primary,
    alignItems: 'center',
    justifyContent: 'center',
  },
  confirmBtnDestructive: { backgroundColor: Colors.danger },
  confirmBtnText: {
    fontSize: FontSize.label,
    fontWeight: '800',
    color: Colors.textOnPrimary,
    letterSpacing: 1,
  },
});
