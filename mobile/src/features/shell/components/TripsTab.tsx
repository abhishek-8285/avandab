import React, { useCallback } from 'react';
import { View, Text, TouchableOpacity } from 'react-native';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { FlashList } from '@shopify/flash-list';
import { TripCard, SkeletonLoader } from '../../../components/TripCard';
import { useLanguageStore } from '../../../stores/languageStore';
import { t } from '../../../i18n';
import { Trip } from '../../../types/api';
import { styles } from '../styles';

export type TripFilter = 'active' | 'history';

interface TripsTabProps {
  trips: Trip[] | undefined;
  isLoading: boolean;
  filter: TripFilter;
  onFilterChange: (filter: TripFilter) => void;
  onStartNav?: (trip: Trip) => void;
}

export function TripsTab({ trips, isLoading, filter, onFilterChange, onStartNav }: TripsTabProps) {
  const { locale } = useLanguageStore();

  // Stable per-trip callback: FlashList rows render memoized TripCards, which
  // only skip re-renders when callback identities survive parent state changes.
  // FlashList rows render memoized TripCards; a memoized row wrapper owns the
  // per-item closure so row props stay referentially stable across re-renders
  // (fresh inline arrows in renderItem would defeat React.memo entirely).
  const renderTripRow = useCallback(
    ({ item }: { item: Trip }) => (
      <TripCard
        tripNumber={item.tripNumber}
        driverName={item.driverName}
        vehiclePlate={item.vehiclePlate}
        origin={item.origin}
        destination={item.destination}
        status={item.status}
        startTime={item.startTime}
        onPress={() => onStartNav && onStartNav(item)}
        onNavigate={() => onStartNav && onStartNav(item)}
      />
    ),
    [onStartNav]
  );

  return (
    <>
      {/* Trip filter chips (trips tab only) */}
      <View style={styles.filterRow}>
        {(['active', 'history'] as const).map((f) => (
          <TouchableOpacity
            key={f}
            style={[styles.filterChip, filter === f && styles.filterChipActive]}
            onPress={() => onFilterChange(f)}
          >
            <Text style={[styles.filterChipText, filter === f && styles.filterChipTextActive]}>
              {f === 'active' ? t('filter.active', 'Active Trips', locale) : t('filter.history', 'Trip History', locale)}
            </Text>
          </TouchableOpacity>
        ))}
      </View>

      {isLoading && (
        <View style={[styles.content, styles.contentPadding]}>
          <SkeletonLoader />
          <SkeletonLoader />
        </View>
      )}
      {!isLoading && (() => {
        // ACTIVE: pending/in-transit work. HISTORY: delivered/completed/cancelled.
        // Derive header + first-card position up front so the FlashList below can
        // inject the section header as ListHeaderComponent (v4 API: no ListHeader).
        const visibleTrips = (trips ?? []).filter((t) =>
          filter === 'active'
            ? t.status === 'PENDING' || t.status === 'IN_TRANSIT'
            : t.status === 'COMPLETED' || t.status === 'CANCELLED'
        );
        const showActiveEmpty = visibleTrips.length === 0 && filter === 'active';
        if (showActiveEmpty) {
          // Honest empty state: no demo trip. Assigned trips appear
          // here once the dispatcher assigns them to this driver.
          return (
            <View style={styles.emptyInfoCard}>
              <View style={styles.emptyStateIconBox}>
                <MaterialCommunityIcons name="truck-delivery-outline" size={32} color="#008069" />
              </View>
              <Text style={styles.infoTitle}>{t('filter.noActive', 'No Active Trips', locale)}</Text>
              <Text style={styles.emptyInfoBody}>
                {t('filter.noActiveBody', 'Trips assigned to you will appear here.', locale)}
              </Text>
            </View>
          );
        } else if (visibleTrips.length === 0) {
          return (
            <View style={styles.emptyInfoCard}>
              <View style={styles.emptyStateIconBox}>
                <MaterialCommunityIcons name="truck-delivery-outline" size={32} color="#008069" />
              </View>
              <Text style={styles.infoTitle}>{t('filter.history', 'No Trip History', locale)}</Text>
              <Text style={styles.emptyInfoBody}>
                Completed and cancelled trips will appear here.
              </Text>
            </View>
          );
        }
        return (
          <FlashList
            data={visibleTrips}
            keyExtractor={(item) => item.id}
            style={styles.content}
            contentContainerStyle={styles.contentPadding}
            renderItem={renderTripRow}
          />
        );
      })()}
    </>
  );
}
