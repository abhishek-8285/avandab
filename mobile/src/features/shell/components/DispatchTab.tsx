import React from 'react';
import { View, Text, ScrollView } from 'react-native';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { DispatchOfferCard } from '../../dispatch/components/DispatchOfferCard';
import { DispatchOffer } from '../../dispatch/types/dispatch';
import { useLanguageStore } from '../../../stores/languageStore';
import { t } from '../../../i18n';
import { styles } from '../styles';

interface DispatchTabProps {
  offers: DispatchOffer[];
  offersLoading: boolean;
  onAccept: (offerId: string) => void;
  onReject: (offerId: string) => void;
}

export function DispatchTab({ offers, offersLoading, onAccept, onReject }: DispatchTabProps) {
  const { locale } = useLanguageStore();

  return (
    <ScrollView style={styles.content} contentContainerStyle={styles.contentPadding}>
      <View style={{ gap: 12 }}>
        {/* Dispatch Header Banner */}
        <View style={styles.dispatchHeaderCard}>
          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
            <MaterialCommunityIcons name="briefcase-check" size={20} color="#008069" />
            <Text style={styles.dispatchHeaderTitle}>{t('dispatch.title', 'DISPATCH LOADS', locale)}</Text>
          </View>
          <Text style={styles.dispatchHeaderSub}>
            {t('dispatch.sub', 'Verified loads from Avandab Fleet Hub. Accept to auto-assign trip.', locale)}
          </Text>
        </View>

        {offers.map((offer) => (
          <DispatchOfferCard
            key={offer.id}
            offer={offer}
            onAccept={onAccept}
            onReject={onReject}
          />
        ))}

        {offers.length === 0 && (
          <View style={styles.emptyInfoCard}>
            <View style={styles.emptyStateIconBox}>
              <MaterialCommunityIcons name="briefcase-search-outline" size={32} color="#008069" />
            </View>
            <Text style={styles.infoTitle}>
              {offersLoading
                ? t('common.loading', 'Loading', locale)
                : t('dispatch.empty', 'No Loads Right Now', locale)}
            </Text>
            <Text style={styles.emptyInfoBody}>
              {t('dispatch.emptyBody', 'New verified loads assigned to you will appear here.', locale)}
            </Text>
          </View>
        )}

      </View>
    </ScrollView>
  );
}
