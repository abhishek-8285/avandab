import React, { useEffect, useState } from 'react';
import { StyleSheet, Text, View, TouchableOpacity, Alert } from 'react-native';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { useQuery } from '@tanstack/react-query';
import { useNavigation } from '@react-navigation/native';
import { Alert as RNAlert, Share } from 'react-native';
import { Colors, Radius, Spacing, FontSize} from '../constants/theme';
import { t } from '../i18n';
import { useLanguageStore } from '../stores/languageStore';
import { getApiBaseURL } from '../constants/network';
import { Card } from '../components/system/Card';
import { DB } from '../services/storage';
import { Telemetry, canPublishFix } from '../services/telemetry';
import { MQTT } from '../services/mqtt';
import { LocationService } from '../native/locationService';
import { useAuthStore } from '../stores/authStore';
import { Trip } from '../types/api';
import { mapTripStatus, RawTrip } from '../utils/tripMapper';
export function DispatchScreen() {
  const locale = useLanguageStore((s) => s.locale);
  const navigation = useNavigation<any>(); const { token } = useAuthStore(); const driverId = useAuthStore.getState().user?.driverId || useAuthStore.getState().user?.id || '';
  const [locationGranted, setLocationGranted] = useState(false);
  const { data: trips } = useQuery<Trip[]>({ queryKey: ['trips', driverId, token], queryFn: async () => { if (!token) return []; try { const res = await fetch(`${getApiBaseURL()}/api/v1/trips?driver_id=me&page=1&limit=50`, { headers: { Authorization: `Bearer ${token}` } }); if (res.status === 401) { useAuthStore.getState().logout(); return []; } if (res.ok) { const json = await res.json(); const mapped = ((json.trips as RawTrip[]) || []).map(mapTripStatus); if (mapped.length > 0) await DB.saveTrips(mapped); return mapped; } } catch {} return await DB.getTrips(); }, enabled: !!token });
  const activeTrip = trips?.find((t) => t.status === 'IN_TRANSIT') ?? trips?.find((t) => t.status === 'PENDING') ?? null;
  // Ticking clock kept in state (not read during render): detention updates each minute.
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const interval = setInterval(() => setNow(Date.now()), 60000);
    return () => clearInterval(interval);
  }, []);
  const detentionMins = (() => {
    if (!activeTrip?.startTime) return 0;
    const d = new Date(activeTrip.startTime);
    if (isNaN(d.getTime())) return 0;
    const mins = Math.floor((now - d.getTime()) / 60000);
    return mins > 30 ? mins - 30 : 0;
  })();
  const detentionCharge = detentionMins > 0 ? Math.round(detentionMins * 5) : 0;
  useEffect(() => {
    LocationService.requestPermissions().then((s) => setLocationGranted(s.granted)).catch(() => {});
  }, []);
  const handleEnableLocation = async () => {
    const perms = await LocationService.requestPermissions();
    if (perms.granted) {
      setLocationGranted(true);
      const loc = await Telemetry.requestLocationPermission();
      // Coarse viewport fallbacks never publish; stale fixes publish flagged.
      if (driverId && canPublishFix(loc) && loc.latitude && loc.longitude && LocationService.shouldAcceptFix(null, null)) {
        MQTT.publishLocation(driverId, loc.latitude, loc.longitude, loc.isStale ? { isStale: true } : undefined);
      }
      Telemetry.startLiveLocationTracking((lat, lng, speedKmh) => {
        if (!driverId) return;
        if (!LocationService.shouldAcceptFix(null, speedKmh ?? null)) return;
        MQTT.publishLocation(driverId, lat, lng);
      });
    } else Alert.alert(t('dispatch.loc_title', 'Location', locale), perms.error || t('dispatch.loc_denied', 'Permission denied', locale));
  };
  const onStartNav = (trip: Trip) => navigation.navigate('ActiveNavigation', { tripId: trip.id, trip });
  const onOpenExpenses = (tripId?: string) => navigation.navigate('Expenses', { tripId });
  const onOpenIssues = () => navigation.navigate('Issues', {});
  const shareLiveLink = async () => {
    if (!activeTrip) return;
    // Mint a real link server-side: ShareMyTrip only signs a link for the trip
    // this driver is assigned to, and returns /share/<token> (PIN + expiry).
    // The old `https://host/t/{tripId}` URL had no route behind it, so every
    // customer who opened what the driver shared got a 404.
    try {
      const res = await fetch(`${getApiBaseURL()}/api/v1/drivers/me/trips/${activeTrip.id}/share`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          ...(token ? { Authorization: `Bearer ${token}` } : {}),
        },
      });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const data = (await res.json()) as { url?: string };
      if (!data.url) throw new Error('share response carried no url');
      await Share.share({ message: `Live tracking ${activeTrip.tripNumber}: ${data.url}`, url: data.url });
    } catch {
      RNAlert.alert(
        t('dispatch.share_failed', 'Share failed', locale),
        t('dispatch.share_failed_body', 'Could not create a live tracking link. Please try again.', locale),
      );
    }
  };
  return (<View style={styles.container}>{activeTrip ? (<Card><View style={styles.infoCardHeader}><Text style={styles.infoTitle}>{t('dispatch.active_trip', 'ACTIVE TRIP', locale)}</Text><Text style={styles.infoMeta}>{activeTrip.tripNumber}</Text></View><View style={styles.routeContainer}><View style={styles.routeRow}><View style={[styles.routeDot, styles.routeDotOrigin]} /><Text style={styles.locationText} numberOfLines={1}>{activeTrip.origin}</Text></View><View style={styles.routeConnector} /><View style={styles.routeRow}><View style={[styles.routeDot, styles.routeDotDest]} /><Text style={styles.locationText} numberOfLines={1}>{activeTrip.destination}</Text></View></View>{detentionCharge > 0 ? (<View style={{ marginTop: Spacing.sm, backgroundColor: Colors.warningBg, borderRadius: Radius.sm, padding: Spacing.sm, flexDirection: 'row', justifyContent: 'space-between' }}><Text style={{ fontSize: FontSize.small, fontWeight: '800', color: Colors.warning }}>{t('dispatch.detention', 'DETENTION', locale)} {detentionMins}{t('trips.unit_min', 'm', locale)}</Text><Text style={{ fontSize: FontSize.small, fontWeight: '800', color: Colors.warning }}>₹{detentionCharge}</Text></View>) : null}<View style={{ flexDirection: 'row', gap: 8, marginTop: Spacing.md }}><TouchableOpacity accessibilityRole="button" style={[styles.actionBtn, styles.actionBtnTeal, { flex: 1 }]} onPress={() => onStartNav(activeTrip)}><MaterialCommunityIcons name="navigation" size={14} color={Colors.textOnPrimary} /><Text style={styles.actionBtnText}>{t('dispatch.navigate', 'NAVIGATE', locale)}</Text></TouchableOpacity><TouchableOpacity accessibilityRole="button" style={[styles.actionBtn, { flex: 1, backgroundColor: Colors.surface, borderWidth: 1, borderColor: Colors.border }]} onPress={() => onOpenExpenses(activeTrip.id)}><MaterialCommunityIcons name="receipt" size={14} color={Colors.primary} /><Text style={[styles.actionBtnText, { color: Colors.primary }]}>{t('dispatch.expense', 'EXPENSE', locale)}</Text></TouchableOpacity></View><View style={{ flexDirection: 'row', gap: 8, marginTop: 8 }}><TouchableOpacity accessibilityRole="button" style={[styles.actionBtn, { flex: 1, backgroundColor: Colors.surface, borderWidth: 1, borderColor: Colors.border }]} onPress={onOpenIssues}><MaterialCommunityIcons name="alert-circle-outline" size={14} color={Colors.warning} /><Text style={[styles.actionBtnText, { color: Colors.textPrimary }]}>{t('dispatch.report_issue', 'REPORT ISSUE', locale)}</Text></TouchableOpacity><TouchableOpacity accessibilityRole="button" style={[styles.actionBtn, { flex: 1, backgroundColor: Colors.surface, borderWidth: 1, borderColor: Colors.border }]} onPress={shareLiveLink}><MaterialCommunityIcons name="share-variant" size={14} color={Colors.primary} /><Text style={[styles.actionBtnText, { color: Colors.primary }]}>{t('dispatch.share_live', 'SHARE LIVE', locale)}</Text></TouchableOpacity></View></Card>) : (<Card><Text style={styles.infoTitle}>{t('dispatch.no_trip', 'NO ACTIVE TRIP', locale)}</Text><Text style={styles.infoBody}>{t('dispatch.no_trip_body', 'You have no dispatched trips. Pull to refresh or contact dispatch.', locale)}</Text></Card>)}<Card><View style={styles.telemetryRow}><Text style={styles.telemetryLabel}>GPS</Text><View style={[styles.statusPill, locationGranted ? styles.statusPillActive : styles.statusPillPending]}><View style={[styles.statusPillDot, { backgroundColor: locationGranted ? Colors.success : Colors.warning }]} /><Text style={[styles.telemetryValue, { color: locationGranted ? Colors.success : Colors.warning }]}>{locationGranted ? t('dispatch.gps_on', 'ON', locale) : t('dispatch.gps_off', 'OFF', locale)}</Text></View></View>{!locationGranted && (<TouchableOpacity accessibilityRole="button" style={[styles.actionBtn, { marginTop: Spacing.sm }]} onPress={handleEnableLocation}><MaterialCommunityIcons name="crosshairs-gps" size={14} color={Colors.textOnPrimary} /><Text style={styles.actionBtnText}>{t('dispatch.enable_location', 'ENABLE LOCATION', locale)}</Text></TouchableOpacity>)}<Text style={[styles.hint, { marginTop: Spacing.sm }]}>{t('dispatch.location_diag', 'Diagnostics in Profile.', locale)}</Text></Card></View>);
}
const styles = StyleSheet.create({
  container: { flex: 1, backgroundColor: Colors.background, padding: Spacing.lg, gap: Spacing.md },
  infoCardHeader: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center', marginBottom: 6 },
  infoTitle: { fontSize: FontSize.body, fontWeight: '800', color: Colors.textPrimary, letterSpacing: 1.5 },
  infoMeta: { fontSize: FontSize.caption, fontWeight: '700', color: Colors.textMuted, letterSpacing: 1 },
  infoBody: { fontSize: FontSize.body, color: Colors.textSecondary, lineHeight: 18, marginBottom: Spacing.md },
  routeContainer: { gap: 0 }, routeRow: { flexDirection: 'row', alignItems: 'center', gap: 10 },
  routeDot: { width: 8, height: 8, borderRadius: 2 }, routeDotOrigin: { backgroundColor: Colors.success }, routeDotDest: { backgroundColor: Colors.danger },
  locationText: { fontSize: FontSize.body, fontWeight: '700', color: Colors.textPrimary, flex: 1 },
  routeConnector: { width: 1, height: 10, backgroundColor: Colors.border, marginLeft: 3.5 },
  hint: { fontSize: FontSize.small, color: Colors.textMuted, fontStyle: 'italic' },
  telemetryRow: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center' },
  telemetryLabel: { fontSize: FontSize.small, fontWeight: '800', color: Colors.textPrimary, letterSpacing: 1 },
  statusPill: { flexDirection: 'row', alignItems: 'center', gap: 5, paddingHorizontal: 8, paddingVertical: 3, borderRadius: 9999 },
  statusPillActive: { backgroundColor: Colors.successBg }, statusPillPending: { backgroundColor: Colors.warningBg },
  statusPillDot: { width: 5, height: 5, borderRadius: 2.5 },
  telemetryValue: { fontSize: FontSize.caption, fontWeight: '800', letterSpacing: 1 },
  actionBtn: { backgroundColor: Colors.chrome, paddingVertical: 12, paddingHorizontal: 14, borderRadius: Radius.sm, flexDirection: 'row', alignItems: 'center', justifyContent: 'center', gap: 8, marginTop: 6 },
  actionBtnTeal: { backgroundColor: Colors.primary }, actionBtnText: { color: Colors.textOnPrimary, fontSize: FontSize.label, fontWeight: '800', letterSpacing: 1.5 },
});
