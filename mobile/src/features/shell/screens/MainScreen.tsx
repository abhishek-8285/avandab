import React, { useState, useEffect, useRef } from 'react';
import { View, Text, TouchableOpacity, StatusBar } from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { useFocusEffect, useNavigation } from '@react-navigation/native';
import { useQuery } from '@tanstack/react-query';
import AsyncStorage from '@react-native-async-storage/async-storage';
import { getApiBaseURL } from '../../../constants/network';
import { apiFetch } from '../../../services/apiClient';
import { PaisaScreen } from '../../../components/PaisaScreen';
import { ComplianceBanner } from '../../../components/ComplianceBanner';
import { VoiceKharchaSheet } from '../../../components/VoiceKharchaSheet';
import { DB } from '../../../services/storage';
import { Telemetry, canPublishFix } from '../../../services/telemetry';
import { Analytics } from '../../../services/analytics';
import { MQTT } from '../../../services/mqtt';
import { SyncEngine } from '../../../services/syncEngine';
import { TripPoller } from '../../../services/tripPoller';
import { NotificationService } from '../../../services/notificationService';
import { useLanguageStore } from '../../../stores/languageStore';
import { useAuthStore } from '../../../stores/authStore';
import { notify } from '../../../stores/noticeStore';
import { t } from '../../../i18n';
import { useDispatchOffers } from '../../dispatch/hooks/useDispatchOffers';
import { Trip } from '../../../types/api';
import { mapTripStatus, RawTrip } from '../../../utils/tripMapper';
import { queryClient } from '../queryClient';
import { styles } from '../styles';
import { AppHeader } from '../components/AppHeader';
import { TripsTab, TripFilter } from '../components/TripsTab';
import { DispatchTab } from '../components/DispatchTab';
import { QuickScanSheet } from '../components/QuickScanSheet';

interface MainScreenProps {
  onOpenSetup?: () => void;
  onStartNav?: (trip: Trip) => void;
  onOpenExpenses?: (tripId?: string) => void;
  onOpenProfile?: () => void;
}

export function MainScreen({ onOpenSetup, onStartNav, onOpenExpenses, onOpenProfile }: MainScreenProps) {
  const navigation = useNavigation<any>();
  const { locale } = useLanguageStore();
  const [activeTab, setActiveTab] = useState<'trips' | 'dispatch' | 'paisa'>('trips');
  const [showQuickScanModal, setShowQuickScanModal] = useState(false);
  const [showVoiceKharchaModal, setShowVoiceKharchaModal] = useState(false);
  const [tripFilter, setTripFilter] = useState<TripFilter>('active');
  const [setupCompleted, setSetupCompleted] = useState(false);

  useFocusEffect(
    React.useCallback(() => {
      AsyncStorage.getItem('@avandab_setup_completed').then((val) => {
        setSetupCompleted(val === 'true');
      });
    }, [])
  );

  const { token, user } = useAuthStore();
  const driverIdentifier = user?.driverId || user?.id || '';
  const localeRef = useRef(locale);
  useEffect(() => {
    localeRef.current = locale;
  }, [locale]);
  const { offers, loading: offersLoading, acceptOffer, rejectOffer } = useDispatchOffers(token ?? undefined);

  const handleOfferAction = async (action: 'accept' | 'reject', offerId: string) => {
    try {
      if (action === 'accept') await acceptOffer(offerId);
      else await rejectOffer(offerId);
      queryClient.invalidateQueries({ queryKey: ['trips'] });
    } catch (e) {
      notify({ title: 'Offer update failed', message: e instanceof Error ? e.message : 'Please try again', tone: 'danger' });
    }
  };

  useEffect(() => {
    Analytics.init();
    if (user?.id) {
      Analytics.identify(user.id, { role: 'fleet_driver', driver_id: user.driverId });
    }
    const activeId = user?.driverId || user?.id;
    if (activeId) {
      MQTT.connect(activeId);
      SyncEngine.startAutoSync(activeId, 15000);
      SyncEngine.flushOfflineQueues().catch(() => {});
      TripPoller.start(activeId);
    }
    // Push-notification dispatch accept: never fabricate trip details from
    // a bare ID. Refresh the real list and land on Trips so the driver
    // opens the authoritative record.
    NotificationService.setOnAcceptDispatch((tripId) => {
      queryClient.invalidateQueries({ queryKey: ['trips'] });
      setActiveTab('trips');
      notify({
        title: t('dispatch.accepted', 'Trip Accepted', localeRef.current),
        message: t('dispatch.acceptedBody', `Trip ${tripId} — opening your trips.`, localeRef.current),
        tone: 'success',
      });
    });

    // In-app dispatch alerts (trip assignment/status pushed over MQTT)
    const unsubscribeDispatch = MQTT.onDispatch((u) => {
      notify({ title: 'DISPATCH UPDATE', message: `Trip ${u.trip_id} · ${u.status || 'update'}`, tone: 'info' });
      queryClient.invalidateQueries({ queryKey: ['trips', driverIdentifier, token] });
    });
    // Auto-accepted trips (poller loop) refresh the list without user action
    const unsubscribeTripAccepted = TripPoller.onTripAccepted(() => {
      queryClient.invalidateQueries({ queryKey: ['trips', driverIdentifier, token] });
    });
    return () => {
      unsubscribeDispatch();
      unsubscribeTripAccepted();
      SyncEngine.stopAutoSync();
    };
  }, [user?.id, user?.driverId, driverIdentifier, token]);

  // Auto-activate location tracking on screen focus and on dispatch tab
  useEffect(() => {
    void (async () => {
      try {
        Analytics.track('driver_gps_permission_requested');
        const loc = await Telemetry.requestLocationPermission();

        // Viewport shows whatever the honest chain returned (live / stale /
        // coarse). Telemetry publish is gated: coarse viewport fallbacks must
        // never leave the device; stale fixes publish ONLY flagged stale.
        const finalLoc = {
          granted: loc.granted,
          latitude: loc.latitude,
          longitude: loc.longitude,
          error: loc.error,
          isStale: loc.isStale,
          isFallback: loc.isFallback,
          lastFixAt: loc.lastFixAt,
        };

        if (canPublishFix(finalLoc) && finalLoc.latitude != null && finalLoc.longitude != null) {
          Analytics.track('driver_gps_location_acquired', { lat: finalLoc.latitude, lng: finalLoc.longitude });
          if (driverIdentifier) {
            MQTT.publishLocation(driverIdentifier, finalLoc.latitude, finalLoc.longitude, finalLoc.isStale ? { isStale: true } : undefined);
          }
        }
        if (finalLoc.granted) {
          Telemetry.startLiveLocationTracking((liveLat, liveLng) => {
            if (driverIdentifier) {
              MQTT.publishLocation(driverIdentifier, liveLat, liveLng);
            }
          });
        }
      } catch (e: any) {
        Analytics.track('driver_gps_error', { error: e.message });
      }
    })();
    // Cleanup on driver switch/unmount: no live listener survives a
    // session change (pairs with Telemetry's single-subscription guard).
    return () => {
      Telemetry.stopLiveLocationTracking();
    };
  }, [driverIdentifier]);

  const { data: trips, isLoading } = useQuery<Trip[]>({
    queryKey: ['trips', driverIdentifier, token],
    queryFn: async () => {
      if (!token) return [];
      try {
        const res = await apiFetch(
          `${getApiBaseURL()}/api/v1/trips?driver_id=me&page=1&limit=50`,
          { headers: { Authorization: `Bearer ${token}` } }
        );
        if (res.ok) {
          const json = await res.json();
          const mapped = ((json.trips as RawTrip[]) || []).map(mapTripStatus);
          if (mapped.length > 0) {
            await DB.saveTrips(mapped);
          }
          return mapped;
        }
      } catch (err) {
        console.log('[TRIP FETCH WARNING]', err);
      }
      return await DB.getTrips();
    },
    enabled: !!token,
  });

  // Trip context for map labels + expense logging: prefer an in-transit trip.
  const activeTrip =
    trips?.find((t) => t.status === 'IN_TRANSIT') ?? trips?.find((t) => t.status === 'PENDING') ?? null;
  // Backend trips expose vehiclePlate only today; surface vehicleId once added.
  const activeVehicleId = activeTrip
    ? ((activeTrip as unknown as { vehicleId?: string }).vehicleId ?? null)
    : null;

  const handleQuickDeliveryProof = () => {
    if (activeTrip) {
      navigation.navigate('DeliveryVerification', { tripId: activeTrip.id });
    } else {
      notify({
        title: t('quick.delivery_proof', 'e-POD Verification', locale),
        message: t('quick.no_active_trip', 'No active trip — start a trip to capture delivery proof.', locale),
        tone: 'warning',
      });
    }
  };

  return (
    <SafeAreaView style={styles.container} edges={['top', 'left', 'right']}>
      <StatusBar barStyle="light-content" backgroundColor="#075e54" />

      <AppHeader
        onOpenProfile={onOpenProfile}
        onOpenQuickScan={() => setShowQuickScanModal(true)}
      />

      {/* WhatsApp Tabs Bar - 3 Operational Tabs */}
      <View style={styles.tabContainer}>
        <TouchableOpacity
          style={[styles.tab, activeTab === 'trips' && styles.activeTab]}
          onPress={() => setActiveTab('trips')}
        >
          <View style={styles.tabLabelRow}>
            <MaterialCommunityIcons name="truck-fast" size={16} color={activeTab === 'trips' ? '#ffffff' : 'rgba(255,255,255,0.7)'} />
            <Text style={[styles.tabText, activeTab === 'trips' && styles.activeTabText]}>{t('tabs.trips', 'TRIPS', locale)}</Text>
          </View>
        </TouchableOpacity>
        <TouchableOpacity
          style={[styles.tab, activeTab === 'dispatch' && styles.activeTab]}
          onPress={() => setActiveTab('dispatch')}
        >
          <View style={styles.tabLabelRow}>
            <MaterialCommunityIcons name="briefcase-plus" size={16} color={activeTab === 'dispatch' ? '#ffffff' : 'rgba(255,255,255,0.7)'} />
            <Text style={[styles.tabText, activeTab === 'dispatch' && styles.activeTabText]}>{t('tabs.dispatch', 'DISPATCH', locale)}</Text>
          </View>
        </TouchableOpacity>
        <TouchableOpacity
          style={[styles.tab, activeTab === 'paisa' && styles.activeTab]}
          onPress={() => setActiveTab('paisa')}
        >
          <View style={styles.tabLabelRow}>
            <MaterialCommunityIcons name="book-open-variant" size={16} color={activeTab === 'paisa' ? '#ffffff' : 'rgba(255,255,255,0.7)'} />
            <Text style={[styles.tabText, activeTab === 'paisa' && styles.activeTabText]}>{t('tabs.paisa', 'KHATA', locale)}</Text>
          </View>
        </TouchableOpacity>
      </View>

      {/* Discrepancy / Incomplete Setup Banner ONLY (Hidden when everything is verified and healthy) */}
      {!setupCompleted && (
        <TouchableOpacity
          style={styles.bannerContainer}
          activeOpacity={0.85}
          onPress={() => onOpenSetup && onOpenSetup()}
        >
          <View style={styles.bannerIconBox}>
            <MaterialCommunityIcons name="alert-circle" size={16} color="#b45309" />
          </View>
          <View style={styles.bannerTextContainer}>
            <Text style={styles.bannerTitle}>{t('section.documents', 'DOCUMENTS INCOMPLETE', locale)}</Text>
            <Text style={styles.bannerSub}>Bank details · Profile photo · Driver docs</Text>
          </View>
          <View style={styles.bannerBtn}>
            <Text style={styles.bannerBtnText}>SETUP</Text>
          </View>
        </TouchableOpacity>
      )}

      {/* Vehicle compliance banner (renders only when a vehicle id is resolvable) */}
      <View style={styles.complianceContainer}>
        <ComplianceBanner vehicleId={activeVehicleId} />
      </View>

      {activeTab === 'trips' && (
        <TripsTab
          trips={trips}
          isLoading={isLoading}
          filter={tripFilter}
          onFilterChange={setTripFilter}
          onStartNav={onStartNav}
        />
      )}

      {activeTab === 'paisa' && (
        <View style={{ flex: 1 }}>
          <PaisaScreen
            tripId={activeTrip?.id}
            onOpenExpenses={() => {
              if (activeTrip?.id) {
                if (onOpenExpenses) onOpenExpenses(activeTrip.id);
                else navigation.navigate('Expenses', { tripId: activeTrip.id });
              } else notify({ title: 'No Active Trip', message: 'Expenses are linked to a trip. Start a trip first.', tone: 'warning' });
            }}
          />
        </View>
      )}

      {activeTab !== 'paisa' && activeTab !== 'trips' && (
        <DispatchTab
          offers={offers}
          offersLoading={offersLoading}
          onAccept={(id) => void handleOfferAction('accept', id)}
          onReject={(id) => void handleOfferAction('reject', id)}
        />
      )}

      {/* WhatsApp Floating Action Button: 1-Tap Voice Kharcha (Vernacular Expenses) */}
      <View style={styles.floatingActionContainer} pointerEvents="box-none">
        <TouchableOpacity
          style={styles.floatingMicBtn}
          activeOpacity={0.85}
          onPress={() => setShowVoiceKharchaModal(true)}
          accessibilityLabel="Voice Kharcha"
        >
          <MaterialCommunityIcons name="microphone" size={26} color="#ffffff" />
        </TouchableOpacity>
      </View>

      {/* INSTANT VERNACULAR VOICE KHARCHA SHEET */}
      <VoiceKharchaSheet
        visible={showVoiceKharchaModal}
        onClose={() => setShowVoiceKharchaModal(false)}
        tripId={activeTrip?.tripNumber || activeTrip?.id}
        onSaved={() => {
          queryClient.invalidateQueries({ queryKey: ['trips'] });
        }}
      />

      <QuickScanSheet
        visible={showQuickScanModal}
        onClose={() => setShowQuickScanModal(false)}
        onOpenExpenses={() => {
          if (activeTrip?.id) {
            if (onOpenExpenses) onOpenExpenses(activeTrip.id);
            else navigation.navigate('Expenses', { tripId: activeTrip.id });
          } else notify({ title: 'No Active Trip', message: 'Expenses are linked to a trip. Start a trip first.', tone: 'warning' });
        }}
        onOpenDeliveryProof={handleQuickDeliveryProof}
      />
    </SafeAreaView>
  );
}
