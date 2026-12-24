import React, { useEffect, useRef, useState } from 'react';
import {
  ActivityIndicator,
  StyleSheet,
  Text,
  View,
  TouchableOpacity,
  ScrollView,
  StatusBar,
  Linking,
  Modal,
  TextInput,
  KeyboardAvoidingView,
  Platform,
} from 'react-native';
import { SafeAreaView, useSafeAreaInsets } from 'react-native-safe-area-context';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { SOSButton } from './SOSButton';
import { LiveDriverTrackingMap } from './LiveDriverTrackingMap';
import { resolvePlaceCoords } from '../utils/geocode';
import { Telemetry } from '../services/telemetry';
import { commandQueue } from '../core/sync/commandQueue';
import { commandProcessor } from '../core/sync/commandProcessor';
import { OfflineQueue } from '../services/offlineQueue';
import { SyncEngine } from '../services/syncEngine';
import { getApiBaseURL } from '../constants/network';
import { apiFetch } from '../services/apiClient';
import { notify, confirm } from '../stores/noticeStore';
import { useAuthStore } from '../stores/authStore';
import { Colors, Font, FontSize} from '../constants/theme';
import { Trip } from '../types/api';


type TripStage = 'TO_PICKUP' | 'IN_TRANSIT' | 'AT_DESTINATION';

interface ActiveNavigationScreenProps {
  tripId?: string;
  trip?: Trip;
  onArriveAtStop: () => void;
  onMenuToggle?: () => void;
  onOpenSupport: () => void;
}

export function ActiveNavigationScreen({
  tripId,
  trip,
  onArriveAtStop,
  onMenuToggle,
  onOpenSupport,
}: ActiveNavigationScreenProps) {
  const insets = useSafeAreaInsets();


  // Resume from the server's trip state instead of always restarting at
  // pickup (a driver reopening a running trip must not see step 1).
  const initialStage: TripStage =
    trip?.status === 'IN_TRANSIT' ? 'IN_TRANSIT' : trip?.status === 'COMPLETED' ? 'AT_DESTINATION' : 'TO_PICKUP';
  const [stage, setStage] = useState<TripStage>(initialStage);
  const [maxUnlockedStage, setMaxUnlockedStage] = useState<number>(
    initialStage === 'AT_DESTINATION' ? 3 : initialStage === 'IN_TRANSIT' ? 2 : 1
  );

  const [expenseModalVisible, setExpenseModalVisible] = useState(false);
  const [expenseAmount, setExpenseAmount] = useState('');
  const [expenseCategory, setExpenseCategory] = useState<'Diesel' | 'Toll' | 'Food' | 'Other'>('Diesel');
  const [expenseSavedMsg, setExpenseSavedMsg] = useState(false);
  const savedMsgTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(
    () => () => {
      if (savedMsgTimer.current) clearTimeout(savedMsgTimer.current);
    },
    []
  );

  // Viewport-only seed (Pune corridor): shown until live GPS arrives. Speed
  // stays null when unknown — never a fabricated 48.
  // No fabricated start point: the map renders only after a real GPS fix.
  const [coords, setCoords] = useState<{ latitude: number | null; longitude: number | null; speedKmh: number | null }>({
    latitude: null,
    longitude: null,
    speedKmh: null,
  });

  React.useEffect(() => {
    Telemetry.startLiveLocationTracking((lat, lng, speedKmh) => {
      setCoords({ latitude: lat, longitude: lng, speedKmh: speedKmh ?? null });
    });
    return () => {
      Telemetry.stopLiveLocationTracking();
    };
  }, []);

  // Real trip data only: missing addresses render as an em dash, never a
  // default city that would look like the driver's actual route.
  const origin = trip?.origin || '—';
  const destination = trip?.destination || '—';
  // Map legs come from real trip data only: a trip without an origin draws no
  // pickup leg instead of one pinned to a default city.
  const pickupLeg = trip?.origin ? resolvePlaceCoords(trip.origin) : null;
  const destinationLeg = trip?.destination ? resolvePlaceCoords(trip.destination) : null;
  const tripNumber = trip?.tripNumber || tripId || '—';
  const vehiclePlate = trip?.vehiclePlate || '—';

  const launchNavigation = (targetLocation: string) => {
    if (!targetLocation || targetLocation === '—') {
      notify({
        title: 'Navigation unavailable',
        message: 'No pickup/destination address is available for this trip.',
        tone: 'warning',
      });
      return;
    }
    const query = encodeURIComponent(targetLocation);
    const navUrl = `geo:0,0?q=${query}`;
    Linking.openURL(navUrl).catch(() => {
      Linking.openURL(`https://www.google.com/maps/search/?api=1&query=${query}`);
    });
  };

  const handleRecordExpense = async () => {
    const amount = parseFloat(expenseAmount);
    if (!amount || amount <= 0) {
      notify({ title: 'Missing Amount', message: 'Please enter expense amount in ₹', tone: 'warning' });
      return;
    }
    if (!tripId) {
      notify({ title: 'No Trip', message: 'This expense cannot be linked to a trip.', tone: 'warning' });
      return;
    }
    const typeMap: Record<string, string> = { Diesel: 'fuel', Toll: 'toll', Food: 'food', Other: 'other' };
    try {
      await OfflineQueue.enqueueExpense({
        trip_id: tripId,
        expense_type: typeMap[expenseCategory] || 'other',
        amount,
        notes: 'Recorded during trip navigation',
        idempotency_key: `nav-exp-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`,
      });
      // Best effort: the durable queue keeps it if offline.
      void SyncEngine.flushOfflineQueues();
      setExpenseModalVisible(false);
      setExpenseAmount('');
      notify({ title: 'Expense saved', message: `₹${amount} added to passbook`, tone: 'success' });
      setExpenseSavedMsg(true);
      if (savedMsgTimer.current) clearTimeout(savedMsgTimer.current);
      savedMsgTimer.current = setTimeout(() => setExpenseSavedMsg(false), 3000);
    } catch (e) {
      notify({
        title: 'Could not save expense',
        message: e instanceof Error ? e.message : 'Try again',
        tone: 'danger',
      });
    }
  };

  const handleOpenEwayBill = async () => {
    if (!tripId) {
      notify({ title: 'E-Way Bill', message: 'No trip is linked to this screen.', tone: 'warning' });
      return;
    }
    try {
      const token = useAuthStore.getState().token;
      const res = await apiFetch(`${getApiBaseURL()}/api/v1/trips/${tripId}/ewaybill`, {
        headers: token ? { Authorization: `Bearer ${token}` } : {},
      });
      if (res.status === 404) {
        notify({ title: 'No E-Way Bill', message: 'No e-way bill is linked to this trip.', tone: 'info' });
        return;
      }
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const data = await res.json();
      notify({
        title: `E-Way Bill ${data.ewb_number ?? ''}`.trim(),
        message: `Status: ${data.status ?? 'unknown'}`,
        tone: 'info',
      });
    } catch (e) {
      notify({ title: 'E-Way Bill', message: e instanceof Error ? e.message : 'Could not load.', tone: 'danger' });
    }
  };

  const handleStepTabClick = (targetStageNum: number, targetStage: TripStage) => {
    if (targetStageNum > maxUnlockedStage) {
      if (targetStageNum === 2) {
        notify({
          title: 'Step 2 Locked',
          message: `You must confirm loading and departure at ${origin} (Step 1) before starting Highway Transit.`,
          tone: 'warning',
        });
      } else if (targetStageNum === 3) {
        notify({
          title: 'Step 3 Locked',
          message: 'You must reach the destination factory (Step 2) before initiating e-POD delivery verification.',
          tone: 'warning',
        });
      }
      return;
    }
    setStage(targetStage);
  };

  const getStageContent = () => {
    switch (stage) {
      case 'TO_PICKUP':
        return {
          badge: 'STEP 1: EN ROUTE TO LOADING',
          badgeBg: Colors.warningBg,
          badgeText: Colors.warningText,
          targetLabel: 'PICKUP WAREHOUSE',
          targetAddress: origin,
          subInfo: '',
          navBtn: 'NAVIGATE TO PICKUP (MAPS)',
          navTarget: origin,
          footerBtn: 'CONFIRM LOADED & START TRANSIT',
          footerIcon: 'truck-fast',
        };
      case 'IN_TRANSIT':
        return {
          badge: 'STEP 2: HIGHWAY TRANSIT',
          badgeBg: Colors.primarySubtle,
          badgeText: Colors.primary,
          targetLabel: 'DELIVERY DESTINATION',
          targetAddress: destination,
          subInfo: '',
          navBtn: 'NAVIGATE TO FACTORY (MAPS)',
          navTarget: destination,
          footerBtn: 'ARRIVED AT DESTINATION FACTORY',
          footerIcon: 'map-marker-check',
        };
      case 'AT_DESTINATION':
        return {
          badge: 'STEP 3: UNLOADING & e-POD',
          badgeBg: Colors.infoBg,
          badgeText: Colors.info,
          targetLabel: 'RECEIVING DOCK',
          targetAddress: destination,
          subInfo: '',
          navBtn: 'VIEW GATE DIRECTIONS (MAPS)',
          navTarget: destination,
          footerBtn: 'COMPLETE e-POD SIGNATURE',
          footerIcon: 'clipboard-check',
        };
    }
  };

  const currentContent = getStageContent();

  // Stage changes are server state, not just UI state: send the real driver
  // command and advance only once the trip command was accepted.
  const syncTripCommand = async (type: string): Promise<boolean> => {
    if (!tripId) return false;
    const token = useAuthStore.getState().token;
    await commandQueue.enqueueCommand(type, { trip_id: tripId });
    if (!token) return false;
    const { synced } = await commandProcessor.flush(token);
    return synced > 0;
  };

  const handlePrimaryAction = () => {
    if (stage === 'TO_PICKUP') {
      void confirm({
        title: 'Confirm Loading Complete',
        message: `Have you loaded the cargo and received the Gate Pass at ${origin}?`,
        confirmLabel: 'Yes, Start Transit',
        cancelLabel: 'Cancel',
      }).then((ok) => {
        if (!ok) return;
        void (async () => {
          const started = await syncTripCommand('START_TRIP');
          if (!started) {
            notify({
              title: 'Not synced',
              message: 'Could not reach the server. Your update is saved on the device and will retry; the trip stage was not advanced.',
              tone: 'warning',
            });
            return;
          }
          // Durable queue: IN_TRANSIT syncs on the next flush even if
          // this attempt is offline.
          await syncTripCommand('IN_TRANSIT');
          setMaxUnlockedStage((prev) => Math.max(prev, 2));
          setStage('IN_TRANSIT');
        })();
      });
    } else if (stage === 'IN_TRANSIT') {
      void confirm({
        title: 'Arrived at Destination',
        message: `Confirm arrival at ${destination} receiving bay?`,
        confirmLabel: 'Confirm Arrival',
        cancelLabel: 'Cancel',
      }).then((ok) => {
        if (!ok) return;
        void (async () => {
          const arrived = await syncTripCommand('ARRIVED_DELIVERY');
          if (!arrived) {
            notify({
              title: 'Not synced',
              message: 'Could not reach the server. Your update is saved on the device and will retry; the trip stage was not advanced.',
              tone: 'warning',
            });
            return;
          }
          setMaxUnlockedStage((prev) => Math.max(prev, 3));
          setStage('AT_DESTINATION');
        })();
      });
    } else if (stage === 'AT_DESTINATION') {
      onArriveAtStop();
    }
  };

  return (
    <SafeAreaView style={styles.safeArea} edges={['top', 'left', 'right']}>
      <StatusBar barStyle="light-content" backgroundColor={Colors.chrome} />

      {/* Clean Compact Header */}
      <View style={styles.header}>
        <View style={styles.headerLeft}>
          <TouchableOpacity
            style={styles.backBtn}
            onPress={onMenuToggle}
            accessibilityRole="button"
            accessibilityLabel="Go back"
            hitSlop={{ top: 10, bottom: 10, left: 10, right: 10 }}
          >
            <MaterialCommunityIcons name="arrow-left" size={22} color={Colors.textOnPrimary} accessible={false} />
          </TouchableOpacity>
          <View>
            <Text style={styles.headerTitle} numberOfLines={1} ellipsizeMode="tail">#{tripNumber}</Text>
            <Text style={styles.headerSubtitle} numberOfLines={1} ellipsizeMode="tail">{vehiclePlate}</Text>
          </View>
        </View>

        <View style={styles.headerRight}>
          <SOSButton
            tripId={tripId}
            vehicleId={vehiclePlate}
            latitude={coords.latitude ?? undefined}
            longitude={coords.longitude ?? undefined}
            style={{ paddingHorizontal: 10, paddingVertical: 5, height: 44 }}
          />
        </View>
      </View>

      {/* Minimal Stepper Bar */}
      <View style={styles.stepperBar}>
        {/* Step 1 */}
        <TouchableOpacity
          style={[styles.stepItem, stage === 'TO_PICKUP' && styles.stepItemActive]}
          onPress={() => handleStepTabClick(1, 'TO_PICKUP')}
          activeOpacity={0.8}
          accessibilityRole="tab"
          accessibilityLabel="Step 1: Pickup"
          accessibilityState={{ selected: stage === 'TO_PICKUP' }}
          hitSlop={{ top: 10, bottom: 10, left: 10, right: 10 }}
        >
          <View style={[styles.stepCircle, maxUnlockedStage > 1 ? styles.stepCircleDone : (stage === 'TO_PICKUP' ? styles.stepCircleActive : null)]}>
            {maxUnlockedStage > 1 ? (
              <MaterialCommunityIcons name="check" size={11} color={Colors.textOnPrimary} accessible={false} />
            ) : (
              <Text style={styles.stepNum}>1</Text>
            )}
          </View>
          <Text style={[styles.stepText, stage === 'TO_PICKUP' && styles.stepTextActive]}>Pickup</Text>
        </TouchableOpacity>

        <View style={styles.stepperLine} />

        {/* Step 2 */}
        <TouchableOpacity
          style={[styles.stepItem, stage === 'IN_TRANSIT' && styles.stepItemActive]}
          onPress={() => handleStepTabClick(2, 'IN_TRANSIT')}
          activeOpacity={0.8}
          accessibilityRole="tab"
          accessibilityLabel="Step 2: Transit"
          accessibilityState={{ selected: stage === 'IN_TRANSIT' }}
          hitSlop={{ top: 10, bottom: 10, left: 10, right: 10 }}
        >
          <View style={[styles.stepCircle, maxUnlockedStage > 2 ? styles.stepCircleDone : (stage === 'IN_TRANSIT' ? styles.stepCircleActive : (maxUnlockedStage < 2 ? styles.stepCircleLocked : null))]}>
            {maxUnlockedStage > 2 ? (
              <MaterialCommunityIcons name="check" size={11} color={Colors.textOnPrimary} accessible={false} />
            ) : maxUnlockedStage < 2 ? (
              <MaterialCommunityIcons name="lock" size={9} color="rgba(255,255,255,0.4)" accessible={false} />
            ) : (
              <Text style={styles.stepNum}>2</Text>
            )}
          </View>
          <Text style={[styles.stepText, stage === 'IN_TRANSIT' && styles.stepTextActive, maxUnlockedStage < 2 && styles.stepTextLocked]}>
            Transit
          </Text>
        </TouchableOpacity>

        <View style={styles.stepperLine} />

        {/* Step 3 */}
        <TouchableOpacity
          style={[styles.stepItem, stage === 'AT_DESTINATION' && styles.stepItemActive]}
          onPress={() => handleStepTabClick(3, 'AT_DESTINATION')}
          activeOpacity={0.8}
          accessibilityRole="tab"
          accessibilityLabel="Step 3: e-POD delivery"
          accessibilityState={{ selected: stage === 'AT_DESTINATION' }}
          hitSlop={{ top: 10, bottom: 10, left: 10, right: 10 }}
        >
          <View style={[styles.stepCircle, stage === 'AT_DESTINATION' ? styles.stepCircleActive : styles.stepCircleLocked]}>
            {maxUnlockedStage < 3 ? (
              <MaterialCommunityIcons name="lock" size={9} color="rgba(255,255,255,0.4)" accessible={false} />
            ) : (
              <Text style={styles.stepNum}>3</Text>
            )}
          </View>
          <Text style={[styles.stepText, stage === 'AT_DESTINATION' && styles.stepTextActive, maxUnlockedStage < 3 && styles.stepTextLocked]}>
            e-POD
          </Text>
        </TouchableOpacity>
      </View>

      {/* Main Body with Clean Spacing */}
      <ScrollView
        style={styles.body}
        contentContainerStyle={[styles.scrollContent, { paddingBottom: 100 }]}
        showsVerticalScrollIndicator={false}
      >
        {expenseSavedMsg && (
          <View style={styles.toast} accessibilityLiveRegion="polite">
            <MaterialCommunityIcons name="check-circle" size={16} color={Colors.primary} accessible={false} />
            <Text style={styles.toastText}>Expense saved to passbook!</Text>
          </View>
        )}

        {/* Hero Card: Single Unified Focus Card */}
        <View style={styles.heroCard}>
          <View style={styles.heroHeaderRow}>
            <View style={[styles.badgePill, { backgroundColor: currentContent.badgeBg }]}>
              <Text style={[styles.badgeText, { color: currentContent.badgeText }]}>{currentContent.badge}</Text>
            </View>
            <View style={styles.liveSpeedPill}>
              <View style={styles.liveDot} />
              <Text style={styles.liveSpeedText}>{coords.speedKmh != null ? `${coords.speedKmh} KM/H` : '-- KM/H'}</Text>
            </View>
          </View>

          <Text style={styles.targetLabel}>{currentContent.targetLabel}</Text>
          <Text style={styles.targetAddress} numberOfLines={2} ellipsizeMode="tail">{currentContent.targetAddress}</Text>
          {currentContent.subInfo ? (
            <Text style={styles.subInfoText} numberOfLines={2} ellipsizeMode="tail">{currentContent.subInfo}</Text>
          ) : null}

          {/* Big High-Contrast Maps CTA */}
          <TouchableOpacity
            style={styles.mapsCTA}
            activeOpacity={0.88}
            onPress={() => launchNavigation(currentContent.navTarget)}
          >
            <MaterialCommunityIcons name="google-maps" size={22} color={Colors.textOnPrimary} accessible={false} />
            <View style={{ flex: 1 }}>
              <Text style={styles.mapsCTATitle}>{currentContent.navBtn}</Text>
              <Text style={styles.mapsCTASub}>Live voice directions</Text>
            </View>
            <MaterialCommunityIcons name="chevron-right" size={22} color={Colors.textOnPrimary} accessible={false} />
          </TouchableOpacity>
        </View>

        {/* Live map: only after a real GPS fix, never a fabricated start point. */}
        {coords.latitude != null && coords.longitude != null ? (
          <LiveDriverTrackingMap
            driverLatitude={coords.latitude}
            driverLongitude={coords.longitude}
            pickupLatitude={pickupLeg?.latitude}
            pickupLongitude={pickupLeg?.longitude}
            destinationLatitude={destinationLeg?.latitude}
            destinationLongitude={destinationLeg?.longitude}
            pickupLabel={origin}
            destinationLabel={destination}
            vehicleLabel={vehiclePlate}
            speedKmh={coords.speedKmh}
            height={240}
            onOpenExternalNav={() => launchNavigation(currentContent.navTarget)}
          />
        ) : (
          <View style={{ backgroundColor: Colors.surface, borderRadius: 16, padding: 20, alignItems: 'center', gap: 8, marginBottom: 12 }}>
            <ActivityIndicator color={Colors.primary} />
            <Text style={{ color: Colors.textMuted, fontSize: FontSize.label, textAlign: 'center' }}>
              Waiting for GPS fix — the map appears when the device reports a location.
            </Text>
          </View>
        )}

        {/* Clean 3-Item Quick Action Row */}
        <View style={styles.actionRow}>
          <TouchableOpacity
            style={styles.actionPill}
            activeOpacity={0.8}
            onPress={() => setExpenseModalVisible(true)}
            accessibilityRole="button"
            accessibilityLabel="Add highway expense"
          >
            <MaterialCommunityIcons name="gas-station" size={18} color={Colors.primary} accessible={false} />
            <Text style={styles.actionPillText}>+ Kharcha</Text>
          </TouchableOpacity>

          <TouchableOpacity
            style={styles.actionPill}
            activeOpacity={0.8}
            onPress={onOpenSupport}
            accessibilityRole="button"
            accessibilityLabel="Open support"
          >
            <MaterialCommunityIcons name="headset" size={18} color={Colors.info} accessible={false} />
            <Text style={styles.actionPillText}>Support</Text>
          </TouchableOpacity>

          <TouchableOpacity
            style={styles.actionPill}
            activeOpacity={0.8}
            onPress={handleOpenEwayBill}
            accessibilityRole="button"
            accessibilityLabel="View GST e-way bill"
          >
            <MaterialCommunityIcons name="shield-check" size={18} color={Colors.primary} accessible={false} />
            <Text style={styles.actionPillText}>E-Way Bill</Text>
          </TouchableOpacity>
        </View>

        {/* Clean Route Overview Summary */}
        <View style={styles.routeCard}>
          <Text style={styles.cardHeader}>CORRIDOR TIMELINE</Text>

          <View style={styles.routeRow}>
            <View style={[styles.dot, { backgroundColor: maxUnlockedStage > 1 ? Colors.primary : Colors.warning }]} />
            <View style={styles.routeDetails}>
              <Text style={styles.routeCity} numberOfLines={1} ellipsizeMode="tail">{origin}</Text>
              <Text style={styles.routeStatus} numberOfLines={1} ellipsizeMode="tail">
                {maxUnlockedStage > 1 ? 'Loaded' : 'Awaiting loading'}
              </Text>
            </View>
          </View>

          <View style={styles.line} />

          <View style={styles.routeRow}>
            <View style={[styles.dot, { backgroundColor: maxUnlockedStage >= 3 ? Colors.info : Colors.modalSub }]} />
            <View style={styles.routeDetails}>
              <Text style={styles.routeCity} numberOfLines={1} ellipsizeMode="tail">{destination}</Text>
              <Text style={styles.routeStatus} numberOfLines={1} ellipsizeMode="tail">
                {maxUnlockedStage >= 3 ? 'Arrived' : (maxUnlockedStage === 2 ? 'In transit' : 'Locked')}
              </Text>
            </View>
          </View>
        </View>
      </ScrollView>

      {/* Pinned Sticky Bottom Action Footer (Unclipped & Focused) */}
      <View style={[styles.stickyFooter, { paddingBottom: Math.max(insets.bottom, 12) }]}>
        <TouchableOpacity
          style={styles.stickyBtn}
          activeOpacity={0.88}
          onPress={handlePrimaryAction}
          accessibilityRole="button"
          accessibilityLabel={currentContent.footerBtn}
        >
          <MaterialCommunityIcons name={currentContent.footerIcon as any} size={20} color={Colors.textOnPrimary} accessible={false} />
          <Text style={styles.stickyBtnText}>{currentContent.footerBtn}</Text>
        </TouchableOpacity>
      </View>

      {/* Quick Kharcha Bottom Sheet Modal */}
      <Modal
        visible={expenseModalVisible}
        transparent
        animationType="slide"
        onRequestClose={() => setExpenseModalVisible(false)}
      >
        <KeyboardAvoidingView
          behavior={Platform.OS === 'ios' ? 'padding' : undefined}
          style={styles.modalOverlay}
        >
          <View style={styles.modalContent}>
            <View style={styles.modalHeader}>
              <Text style={styles.modalTitle}>Add Highway Expense</Text>
              <TouchableOpacity
                onPress={() => setExpenseModalVisible(false)}
                accessibilityRole="button"
                accessibilityLabel="Close expense form"
                hitSlop={{ top: 12, bottom: 12, left: 12, right: 12 }}
              >
                <MaterialCommunityIcons name="close" size={22} color={Colors.textSecondary} accessible={false} />
              </TouchableOpacity>
            </View>

            <View style={styles.chipsRow}>
              {(['Diesel', 'Toll', 'Food', 'Other'] as const).map((cat) => (
                <TouchableOpacity
                  key={cat}
                  style={[styles.chip, expenseCategory === cat && styles.chipActive]}
                  onPress={() => setExpenseCategory(cat)}
                  accessibilityRole="radio"
                  accessibilityLabel={`${cat} expense category`}
                  accessibilityState={{ selected: expenseCategory === cat }}
                  hitSlop={{ top: 8, bottom: 8, left: 8, right: 8 }}
                >
                  <View style={styles.chipContent}>
                    <MaterialCommunityIcons
                      name={cat === 'Diesel' ? 'gas-station' : cat === 'Toll' ? 'road-variant' : cat === 'Food' ? 'food' : 'package-variant'}
                      size={13}
                      color={expenseCategory === cat ? Colors.primary : Colors.textSecondary}
                      accessible={false}
                    />
                    <Text style={[styles.chipText, expenseCategory === cat && styles.chipTextActive]}>{cat}</Text>
                  </View>
                </TouchableOpacity>
              ))}
            </View>

            <TextInput
              style={styles.amountInput}
              keyboardType="decimal-pad"
              placeholder="e.g. ₹1500"
              placeholderTextColor={Colors.modalSub}
              accessibilityLabel="Expense amount in rupees"
              autoComplete="off"
              textContentType="none"
              value={expenseAmount}
              onChangeText={setExpenseAmount}
            />

            <View style={styles.quickPills}>
              {['500', '1000', '2000', '3500'].map((amt) => (
                <TouchableOpacity
                  key={amt}
                  style={styles.pill}
                  onPress={() => setExpenseAmount(amt)}
                  accessibilityRole="button"
                  accessibilityLabel={`Set expense amount to ${amt} rupees`}
                  hitSlop={{ top: 8, bottom: 8, left: 8, right: 8 }}
                >
                  <Text style={styles.pillText}>+₹{amt}</Text>
                </TouchableOpacity>
              ))}
            </View>

            <TouchableOpacity
              style={styles.modalBtn}
              activeOpacity={0.88}
              onPress={handleRecordExpense}
            >
              <Text style={styles.modalBtnText}>SAVE EXPENSE</Text>
            </TouchableOpacity>
          </View>
        </KeyboardAvoidingView>
      </Modal>
    </SafeAreaView>
  );
}

const styles = StyleSheet.create({
  safeArea: {
    flex: 1,
    backgroundColor: Colors.chrome,
  },
  header: {
    backgroundColor: Colors.chrome,
    paddingHorizontal: 16,
    paddingVertical: 10,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
  },
  headerLeft: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
  },
  backBtn: {
    width: 32,
    height: 32,
    borderRadius: 16,
    backgroundColor: 'rgba(255,255,255,0.14)',
    alignItems: 'center',
    justifyContent: 'center',
  },
  headerTitle: {
    fontSize: FontSize.heading,
    fontWeight: '800',
    color: Colors.textOnPrimary,
  },
  headerSubtitle: {
    fontSize: FontSize.label,
    color: Colors.primary,
    fontWeight: '600',
  },
  headerRight: {
    flexDirection: 'row',
    alignItems: 'center',
  },
  stepperBar: {
    backgroundColor: Colors.chromeDark,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 20,
    paddingVertical: 8,
  },
  stepItem: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingVertical: 2,
  },
  stepItemActive: {
    borderBottomWidth: 2,
    borderBottomColor: Colors.accent,
  },
  stepCircle: {
    width: 16,
    height: 16,
    borderRadius: 8,
    backgroundColor: 'rgba(255,255,255,0.2)',
    alignItems: 'center',
    justifyContent: 'center',
  },
  stepCircleActive: {
    backgroundColor: Colors.accent,
  },
  stepCircleDone: {
    backgroundColor: Colors.primary,
  },
  stepCircleLocked: {
    backgroundColor: 'rgba(255,255,255,0.1)',
  },
  stepNum: {
    fontSize: FontSize.caption,
    fontWeight: '800',
    color: Colors.textOnPrimary,
  },
  stepText: {
    fontSize: FontSize.label,
    fontWeight: '700',
    color: 'rgba(255,255,255,0.7)',
  },
  stepTextActive: {
    color: Colors.textOnPrimary,
  },
  stepTextLocked: {
    color: 'rgba(255,255,255,0.4)',
  },
  stepperLine: {
    width: 14,
    height: 1,
    backgroundColor: 'rgba(255,255,255,0.2)',
  },
  body: {
    flex: 1,
    backgroundColor: Colors.background,
  },
  scrollContent: {
    padding: 14,
    gap: 12,
  },
  toast: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    backgroundColor: Colors.primarySubtle,
    padding: 10,
    borderRadius: 8,
    borderWidth: 1,
    borderColor: Colors.accent,
  },
  toastText: {
    fontSize: FontSize.label,
    fontWeight: '700',
    color: Colors.primary,
  },
  heroCard: {
    backgroundColor: Colors.chrome,
    borderRadius: 14,
    padding: 16,
    elevation: 3,
  },
  heroHeaderRow: {
    flexDirection: 'row',
    justifyContent: 'space-between',
    alignItems: 'center',
  },
  badgePill: {
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: 6,
  },
  badgeText: {
    fontSize: FontSize.caption,
    fontWeight: '800',
    letterSpacing: 0.5,
  },
  liveSpeedPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    backgroundColor: 'rgba(0,0,0,0.25)',
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: 8,
  },
  liveDot: {
    width: 6,
    height: 6,
    borderRadius: 3,
    backgroundColor: Colors.accent,
  },
  liveSpeedText: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.body,
    fontWeight: '900',
    fontFamily: Font.mono,
  },
  targetLabel: {
    color: Colors.primary,
    fontSize: FontSize.caption,
    fontWeight: '800',
    letterSpacing: 0.5,
    marginTop: 10,
  },
  targetAddress: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.section,
    fontWeight: '800',
    marginTop: 2,
  },
  subInfoText: {
    color: Colors.primary,
    fontSize: FontSize.label,
    marginTop: 2,
    marginBottom: 14,
  },
  mapsCTA: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    backgroundColor: Colors.primary,
    paddingHorizontal: 12,
    paddingVertical: 10,
    borderRadius: 10,
    borderWidth: 1,
    borderColor: Colors.accent,
  },
  mapsCTATitle: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.label,
    fontWeight: '800',
    letterSpacing: 0.5,
  },
  mapsCTASub: {
    color: Colors.primary,
    fontSize: FontSize.caption,
  },
  actionRow: {
    flexDirection: 'row',
    gap: 8,
  },
  actionPill: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 6,
    backgroundColor: Colors.surface,
    paddingVertical: 10,
    minHeight: 44,
    borderRadius: 10,
    borderWidth: 1,
    borderColor: Colors.borderStrong,
    elevation: 1,
  },
  actionPillText: {
    fontSize: FontSize.label,
    fontWeight: '700',
    color: Colors.textPrimary,
  },
  routeCard: {
    backgroundColor: Colors.surface,
    borderRadius: 12,
    padding: 14,
    borderWidth: 1,
    borderColor: Colors.borderStrong,
  },
  cardHeader: {
    fontSize: FontSize.small,
    fontWeight: '800',
    color: Colors.textSecondary,
    letterSpacing: 0.5,
    marginBottom: 10,
  },
  routeRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
  },
  dot: {
    width: 10,
    height: 10,
    borderRadius: 5,
  },
  routeDetails: {
    flex: 1,
  },
  routeCity: {
    fontSize: FontSize.bodyLarge,
    fontWeight: '800',
    color: Colors.textPrimary,
  },
  routeStatus: {
    fontSize: FontSize.small,
    color: Colors.textSecondary,
    marginTop: 1,
  },
  line: {
    width: 2,
    height: 14,
    backgroundColor: Colors.borderStrong,
    marginLeft: 4,
    marginVertical: 3,
  },
  stickyFooter: {
    position: 'absolute',
    bottom: 0,
    left: 0,
    right: 0,
    backgroundColor: Colors.surface,
    paddingHorizontal: 14,
    paddingTop: 10,
    borderTopWidth: 1,
    borderTopColor: Colors.borderStrong,
    elevation: 8,
  },
  stickyBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 6,
    backgroundColor: Colors.primary,
    paddingVertical: 12,
    borderRadius: 10,
  },
  stickyBtnText: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.body,
    fontWeight: '800',
    letterSpacing: 0.5,
  },
  modalOverlay: {
    flex: 1,
    backgroundColor: 'rgba(0,0,0,0.5)',
    justifyContent: 'flex-end',
  },
  modalContent: {
    backgroundColor: Colors.surface,
    borderTopLeftRadius: 18,
    borderTopRightRadius: 18,
    padding: 18,
    paddingBottom: 32,
  },
  modalHeader: {
    flexDirection: 'row',
    justifyContent: 'space-between',
    alignItems: 'center',
    marginBottom: 14,
  },
  modalTitle: {
    fontSize: FontSize.title,
    fontWeight: '800',
    color: Colors.textPrimary,
  },
  chipsRow: {
    flexDirection: 'row',
    gap: 6,
    marginBottom: 12,
  },
  chip: {
    flex: 1,
    paddingVertical: 6,
    backgroundColor: Colors.skeleton,
    borderRadius: 6,
    alignItems: 'center',
  },
  chipActive: {
    backgroundColor: Colors.primarySubtle,
    borderWidth: 1,
    borderColor: Colors.accent,
  },
  chipContent: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
  },
  chipText: {
    fontSize: FontSize.small,
    fontWeight: '700',
    color: Colors.textSecondary,
  },
  chipTextActive: {
    color: Colors.primary,
  },
  amountInput: {
    backgroundColor: Colors.surfaceSecondary,
    borderRadius: 8,
    paddingHorizontal: 12,
    paddingVertical: 10,
    fontSize: FontSize.heading,
    fontWeight: '800',
    color: Colors.textPrimary,
    borderWidth: 1,
    borderColor: Colors.borderStrong,
  },
  quickPills: {
    flexDirection: 'row',
    gap: 6,
    marginTop: 8,
  },
  pill: {
    flex: 1,
    paddingVertical: 5,
    backgroundColor: Colors.skeleton,
    borderRadius: 5,
    alignItems: 'center',
  },
  pillText: {
    fontSize: FontSize.small,
    fontWeight: '700',
    color: Colors.primary,
  },
  modalBtn: {
    backgroundColor: Colors.primary,
    paddingVertical: 12,
    borderRadius: 8,
    alignItems: 'center',
    marginTop: 14,
  },
  modalBtnText: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.body,
    fontWeight: '800',
  },
});
