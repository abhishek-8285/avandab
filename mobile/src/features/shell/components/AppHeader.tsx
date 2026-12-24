import React from 'react';
import { View, Text, TouchableOpacity } from 'react-native';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { useNavigation } from '@react-navigation/native';
import { useLanguageStore } from '../../../stores/languageStore';
import { useAuthStore } from '../../../stores/authStore';
import { t } from '../../../i18n';
import { SyncStatusBar } from '../../../components/SyncStatusBar';
import { styles } from '../styles';

interface AppHeaderProps {
  onOpenProfile?: () => void;
  onOpenQuickScan: () => void;
}

export function AppHeader({ onOpenProfile, onOpenQuickScan }: AppHeaderProps) {
  const navigation = useNavigation<any>();
  const { locale } = useLanguageStore();
  const user = useAuthStore((s) => s.user);

  return (
    <View style={styles.header}>
      {/* Row 1: Brand Title & Action Icons */}
      <View style={styles.headerTopRow}>
        <View style={styles.brandTitleBlock}>
          <Text style={styles.headerTitle}>{locale === 'en' ? 'Avandab' : t('app.brand', 'Avandab', locale)}</Text>
        </View>

        <View style={styles.headerActionRow}>
          <TouchableOpacity
            style={styles.headerIconBtn}
            onPress={onOpenQuickScan}
            accessibilityLabel="Quick Camera & Scan"
            hitSlop={{ top: 15, bottom: 15, left: 15, right: 15 }}
          >
            <MaterialCommunityIcons name="camera-outline" size={22} color="#ffffff" />
          </TouchableOpacity>

          <TouchableOpacity
            style={styles.headerIconBtn}
            onPress={() => onOpenProfile ? onOpenProfile() : navigation.navigate('Profile')}
            accessibilityLabel="Settings & Profile"
            hitSlop={{ top: 15, bottom: 15, left: 15, right: 15 }}
          >
            <MaterialCommunityIcons name="dots-vertical" size={24} color="#ffffff" />
          </TouchableOpacity>
        </View>
      </View>

      {/* Row 2: Driver identity & Sync / Online status */}
      <View style={styles.headerBottomRow}>
        <TouchableOpacity
          style={styles.driverSubRow}
          activeOpacity={0.8}
          onPress={() => onOpenProfile ? onOpenProfile() : navigation.navigate('Profile')}
          hitSlop={{ top: 10, bottom: 10, left: 10, right: 10 }}
        >
          <MaterialCommunityIcons name="account-circle" size={16} color="#dcf8c6" />
          <Text style={styles.headerSubtitle}>
            {user
              ? `${user.name} · #${(user.driverId || user.id || '').replace(/[^a-zA-Z0-9]/g, '').slice(-6).toUpperCase()}`
              : 'Fleet Driver'}
          </Text>
          <MaterialCommunityIcons name="chevron-right" size={14} color="#dcf8c6" />
        </TouchableOpacity>

        <SyncStatusBar />
      </View>
    </View>
  );
}
