import React from 'react';
import { Modal, View, Text, TouchableOpacity } from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { useLanguageStore } from '../../../stores/languageStore';
import { t } from '../../../i18n';
import { styles } from '../styles';

interface QuickScanSheetProps {
  visible: boolean;
  onClose: () => void;
  onOpenExpenses: () => void;
  onOpenDeliveryProof: () => void;
}

export function QuickScanSheet({ visible, onClose, onOpenExpenses, onOpenDeliveryProof }: QuickScanSheetProps) {
  const { locale } = useLanguageStore();
  const insets = useSafeAreaInsets();

  return (
    <Modal visible={visible} transparent animationType="slide" onRequestClose={onClose}>
      <View style={styles.quickModalOverlay}>
        <View style={[styles.quickModalCard, { paddingBottom: 24 + insets.bottom }]}>
          <View style={styles.quickModalHeader}>
            <Text style={styles.quickModalTitle}>{t('header.quick_scan', 'Quick Camera & Scan', locale)}</Text>
            <TouchableOpacity onPress={onClose} accessibilityRole="button" accessibilityLabel="Close quick scan">
              <MaterialCommunityIcons name="close" size={24} color="#667781" />
            </TouchableOpacity>
          </View>

          <TouchableOpacity
            style={styles.quickActionItem}
            onPress={() => {
              onClose();
              onOpenExpenses();
            }}
          >
            <View style={[styles.quickIconBox, { backgroundColor: '#e7ffdb' }]}>
              <MaterialCommunityIcons name="receipt" size={22} color="#008069" />
            </View>
            <View style={{ flex: 1 }}>
              <Text style={styles.quickItemTitle}>{t('quick.log_fuel', 'Log Fuel / Expense Receipt', locale)}</Text>
              <Text style={styles.quickItemSub}>{t('quick.log_fuel_sub', 'Capture receipt photo for instant reimbursement', locale)}</Text>
            </View>
          </TouchableOpacity>

          <TouchableOpacity
            style={styles.quickActionItem}
            onPress={() => {
              onClose();
              onOpenDeliveryProof();
            }}
          >
            <View style={[styles.quickIconBox, { backgroundColor: '#fef3c7' }]}>
              <MaterialCommunityIcons name="camera-document" size={22} color="#b45309" />
            </View>
            <View style={{ flex: 1 }}>
              <Text style={styles.quickItemTitle}>{t('quick.delivery_proof', 'Proof of Delivery (e-POD)', locale)}</Text>
              <Text style={styles.quickItemSub}>{t('quick.delivery_proof_sub', 'Unloading signature & stamped gate pass capture', locale)}</Text>
            </View>
          </TouchableOpacity>
        </View>
      </View>
    </Modal>
  );
}
