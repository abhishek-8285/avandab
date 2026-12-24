import React, { useEffect, useMemo, useRef } from 'react';
import { StyleSheet, View, Text, TouchableOpacity, Linking } from 'react-native';
import { MaterialCommunityIcons } from '@expo/vector-icons';
import { Colors, Font, Radius, FontSize } from '../constants/theme';

// Web counterpart of LiveDriverTrackingMap.tsx. Metro resolves .web.tsx first
// on web, so react-native-webview never renders its "not supported on this
// platform" placeholder. The map itself is Leaflet in a same-origin srcdoc
// iframe (the exact stack the native WebView uses), with OSM tiles.

interface LiveDriverTrackingMapProps {
  driverLatitude: number;
  driverLongitude: number;
  pickupLatitude?: number;
  pickupLongitude?: number;
  destinationLatitude?: number;
  destinationLongitude?: number;
  pickupLabel?: string;
  destinationLabel?: string;
  vehicleLabel?: string;
  speedKmh?: number | null;
  height?: number;
  onOpenExternalNav?: () => void;
}

const isPoint = (lat?: number, lng?: number): boolean =>
  typeof lat === 'number' && Number.isFinite(lat) && typeof lng === 'number' && Number.isFinite(lng);

interface MapHtmlOptions {
  pickup: [number, number] | null;
  destination: [number, number] | null;
}

const pairJS = (point: [number, number] | null): string => (point ? `[${point[0]}, ${point[1]}]` : 'null');

function buildMapHtml({ pickup, destination }: MapHtmlOptions): string {
  return `
<!DOCTYPE html>
<html>
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <link rel="stylesheet" href="https://unpkg.com/leaflet@1.9.4/dist/leaflet.css" />
  <script src="https://unpkg.com/leaflet@1.9.4/dist/leaflet.js"></script>
  <style>
    html, body, #map {
      margin: 0;
      padding: 0;
      width: 100%;
      height: 100%;
      background: ${Colors.mapDark};
      overflow: hidden;
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    }
    .offline-note {
      display: flex;
      align-items: center;
      justify-content: center;
      height: 100%;
      color: #94a3b8;
      font: 500 13px system-ui, sans-serif;
      text-align: center;
      padding: 0 16px;
    }
    .leaflet-container { background: ${Colors.mapDark}; }
    .leaflet-control-attribution {
      background: rgba(15, 23, 42, 0.75) !important;
      color: #94a3b8 !important;
      font-size: 9px !important;
      padding: 1px 5px !important;
    }
    .leaflet-control-attribution a { color: #94a3b8 !important; }
    /* keep attribution clear of the floating toolbar drawn by the parent */
    .leaflet-bottom.leaflet-left { bottom: 52px; }
    .custom-div-icon {
      background: transparent;
      border: none;
    }
    .truck-marker {
      position: relative;
      display: flex;
      align-items: center;
      justify-content: center;
      width: 36px;
      height: 36px;
      border-radius: 50%;
      background: ${Colors.primary};
      border: 2px solid ${Colors.surface};
      box-shadow: 0 3px 10px rgba(0,0,0,0.5);
    }
    .truck-pulse {
      position: absolute;
      width: 48px;
      height: 48px;
      border-radius: 50%;
      background: rgba(37, 211, 102, 0.4);
      animation: pulse 2s infinite ease-out;
      pointer-events: none;
    }
    @keyframes pulse {
      0% { transform: scale(0.6); opacity: 1; }
      100% { transform: scale(1.6); opacity: 0; }
    }
    .pin-badge {
      display: inline-flex;
      align-items: center;
      gap: 4px;
      padding: 3px 8px;
      border-radius: 12px;
      font-size: ${FontSize.small}px;
      font-weight: 800;
      color: ${Colors.textOnPrimary};
      white-space: nowrap;
      box-shadow: 0 2px 6px rgba(0,0,0,0.4);
      border: 1px solid rgba(255,255,255,0.6);
    }
    .pin-pickup { background: ${Colors.successDark}; }
    .pin-dest { background: ${Colors.danger}; }
  </style>
</head>
<body>
  <div id="map"></div>
  <script>
    // unpkg is the only Leaflet source: offline the script never loads and
    // the map constructor below throws. Say so instead of a dead map.
    if (typeof L === 'undefined') {
      document.getElementById('map').innerHTML =
        '<div class="offline-note">Map unavailable offline — live position and trip details still update.</div>';
    } else {
    var INDIA_PAN_BOUNDS = [[4.0, 65.0], [38.5, 100.0]];
    var map = L.map('map', {
      zoomControl: false,
      attributionControl: true,
      minZoom: 4,
      maxZoom: 19,
      maxBounds: INDIA_PAN_BOUNDS,
      maxBoundsViscosity: 1.0
    }).setView([22.0, 79.0], 5);

    L.tileLayer('https://tile.openstreetmap.org/{z}/{x}/{y}.png', {
      minZoom: 4,
      maxZoom: 19,
      attribution: '&copy; <a href="https://www.openstreetmap.org/copyright" target="_blank" rel="noopener">OpenStreetMap</a>'
    }).addTo(map);

    // Route coordinates. Legs without real trip coords are null and get
    // filtered out, so an unknown leg never fabricates a route.
    var pickup = ${pairJS(pickup)};
    var dest = ${pairJS(destination)};

    // Draw route polyline (the driver leg is appended once GPS arrives)
    var routeLine = L.polyline([pickup, dest].filter(Boolean), {
      color: '${Colors.primary}',
      weight: 5,
      opacity: 0.85,
      dashArray: '8, 6',
      lineJoin: 'round'
    }).addTo(map);

    // Pickup Marker
    var pickupIcon = L.divIcon({
      className: 'custom-div-icon',
      html: '<div class="pin-badge pin-pickup"><svg viewBox="0 0 24 24" width="12" height="12" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"/><polyline points="3.27 6.96 12 12.01 20.73 6.96"/><line x1="12" y1="22.08" x2="12" y2="12"/></svg> ORIGIN</div>',
      iconSize: [60, 20],
      iconAnchor: [30, 25]
    });
    if (pickup) L.marker(pickup, { icon: pickupIcon }).addTo(map);

    // Destination Marker
    var destIcon = L.divIcon({
      className: 'custom-div-icon',
      html: '<div class="pin-badge pin-dest"><svg viewBox="0 0 24 24" width="12" height="12" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M20 10c0 6-8 12-8 12s-8-6-8-12a8 8 0 0 1 16 0Z"/><circle cx="12" cy="10" r="3"/></svg> DESTINATION</div>',
      iconSize: [80, 20],
      iconAnchor: [40, 25]
    });
    if (dest) L.marker(dest, { icon: destIcon }).addTo(map);

    // Live Truck Marker (created on the first real GPS fix)
    var truckIcon = L.divIcon({
      className: 'custom-div-icon',
      html: '<div class="truck-pulse"></div><div class="truck-marker"><svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="${Colors.surface}" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M14 18V6a2 2 0 0 0-2-2H4a2 2 0 0 0-2 2v11a1 1 0 0 0 1 1h2"/><path d="M15 18H9"/><path d="M19 18h2a1 1 0 0 0 1-1v-3.65a1 1 0 0 0-.22-.624l-3.48-4.35A1 1 0 0 0 17.52 8H14"/><circle cx="17" cy="18" r="2" fill="${Colors.surface}"/><circle cx="7" cy="18" r="2" fill="${Colors.surface}"/></svg></div>',
      iconSize: [36, 36],
      iconAnchor: [18, 18]
    });
    var truckMarker = null;

    // Frame the known trip legs before GPS arrives; the driver leg joins them
    // on the first fix.
    var legBounds = L.latLngBounds([pickup, dest].filter(Boolean));
    if (legBounds.isValid()) map.fitBounds(legBounds, { padding: [40, 40] });

    window.setDriver = function(lat, lng, fit) {
      var driver = [lat, lng];
      if (!truckMarker) {
        truckMarker = L.marker(driver, { icon: truckIcon }).addTo(map);
      } else {
        truckMarker.setLatLng(driver);
      }
      routeLine.setLatLngs([pickup, driver, dest].filter(Boolean));
      if (fit) {
        map.fitBounds(L.latLngBounds([pickup, driver, dest].filter(Boolean)), { padding: [40, 40] });
      }
    };

    window.recenter = function() {
      if (truckMarker) {
        map.setView(truckMarker.getLatLng(), 13, { animate: true });
      }
    };

    // The parent frame pushes GPS ticks in here; it never reloads the map.
    window.addEventListener('message', function(event) {
      var data = event.data || {};
      if (data.type === 'driver' &&
          typeof data.latitude === 'number' && typeof data.longitude === 'number') {
        window.setDriver(data.latitude, data.longitude, data.fit === true);
      } else if (data.type === 'recenter') {
        window.recenter();
      }
    });
    }
  </script>
</body>
</html>
  `;
}

export function LiveDriverTrackingMap({
  driverLatitude,
  driverLongitude,
  pickupLatitude,
  pickupLongitude,
  destinationLatitude,
  destinationLongitude,
  // Same contract as native: a missing leg draws nothing rather than a
  // fabricated route, and labels are presentation only.
  pickupLabel = '',
  destinationLabel = '',
  vehicleLabel = '',
  speedKmh = null,
  height = 280,
  onOpenExternalNav,
}: LiveDriverTrackingMapProps) {
  const iframeRef = useRef<HTMLIFrameElement | null>(null);

  const hasDriver = isPoint(driverLatitude, driverLongitude);
  const hasPickup = isPoint(pickupLatitude, pickupLongitude);
  const hasDest = isPoint(destinationLatitude, destinationLongitude);

  const mapHtml = useMemo(
    () =>
      buildMapHtml({
        pickup: hasPickup ? [pickupLatitude as number, pickupLongitude as number] : null,
        destination: hasDest ? [destinationLatitude as number, destinationLongitude as number] : null,
      }),
    // Driver position is deliberately absent: it is postMessage'd into the
    // live map so a GPS tick never reloads (and resets) the iframe.
    [hasPickup, pickupLatitude, pickupLongitude, hasDest, destinationLatitude, destinationLongitude]
  );

  const postToMap = (message: unknown) => {
    iframeRef.current?.contentWindow?.postMessage(message, '*');
  };

  useEffect(() => {
    if (!hasDriver) return;
    postToMap({ type: 'driver', latitude: driverLatitude, longitude: driverLongitude });
  }, [hasDriver, driverLatitude, driverLongitude]);

  const handleRecenter = () => {
    if (!hasDriver) return;
    postToMap({ type: 'recenter' });
  };

  const handleExternalNav = () => {
    if (onOpenExternalNav) {
      onOpenExternalNav();
      return;
    }
    // No fabricated destination: without a label just open maps.
    const destination = destinationLabel ? encodeURIComponent(destinationLabel) : null;
    const url = destination
      ? `https://www.google.com/maps/dir/?api=1&destination=${destination}`
      : 'https://www.google.com/maps';
    Linking.openURL(url).catch(() => {});
  };

  return (
    <View style={[styles.container, { height }]}>
      {hasDriver ? (
        <iframe
          ref={iframeRef}
          title="Live driver map"
          data-testid="live-driver-map-web"
          srcDoc={mapHtml}
          onLoad={() =>
            postToMap({ type: 'driver', latitude: driverLatitude, longitude: driverLongitude, fit: true })
          }
          style={{ width: '100%', height, border: 'none', backgroundColor: Colors.mapDark }}
        />
      ) : (
        <View style={[styles.waiting, { height }]}>
          <MaterialCommunityIcons name="crosshairs-gps" size={28} color={Colors.textMuted} />
          <Text style={styles.waitingTitle}>Waiting for GPS fix</Text>
          <Text style={styles.waitingSub}>The map appears when the device reports a location.</Text>
        </View>
      )}

      {/* Top Status Header Overlay */}
      <View style={styles.topOverlay} pointerEvents="box-none">
        <View style={styles.livePill}>
          <View style={styles.pulseDot} />
          <Text style={styles.liveText}>{hasDriver ? 'LIVE GPS' : 'AWAITING GPS'}</Text>
        </View>
        <View style={styles.speedPill}>
          <MaterialCommunityIcons name="speedometer" size={12} color={Colors.textOnPrimary} />
          <Text style={styles.speedText}>{speedKmh != null ? `${speedKmh} KM/H` : '-- KM/H'}</Text>
        </View>
        <Text style={styles.vehicleText}>{vehicleLabel}</Text>
      </View>

      {/* Bottom Floating Control Toolbar */}
      <View style={styles.bottomControls} pointerEvents="box-none">
        <TouchableOpacity
          style={[styles.recenterBtn, !hasDriver && styles.controlDisabled]}
          activeOpacity={0.8}
          onPress={handleRecenter}
          disabled={!hasDriver}
          accessibilityLabel="Center on Vehicle"
        >
          <MaterialCommunityIcons name="crosshairs-gps" size={18} color={Colors.primary} />
          <Text style={styles.recenterBtnText}>RECENTER</Text>
        </TouchableOpacity>

        <TouchableOpacity
          style={styles.navActionBtn}
          activeOpacity={0.85}
          onPress={handleExternalNav}
          accessibilityLabel="Turn-by-turn Navigation"
        >
          <MaterialCommunityIcons name="navigation-variant" size={18} color={Colors.textOnPrimary} />
          <Text style={styles.navActionBtnText}>TURN-BY-TURN</Text>
        </TouchableOpacity>
      </View>
    </View>
  );
}

const styles = StyleSheet.create({
  container: {
    width: '100%',
    borderRadius: Radius.lg,
    overflow: 'hidden',
    backgroundColor: Colors.mapDark,
    borderWidth: 1,
    borderColor: 'rgba(255,255,255,0.12)',
    position: 'relative',
    elevation: 4,
    shadowColor: Colors.textPrimary,
    shadowOffset: { width: 0, height: 2 },
    shadowOpacity: 0.25,
    shadowRadius: 4,
  },
  waiting: {
    width: '100%',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 8,
    paddingHorizontal: 24,
    backgroundColor: Colors.mapDark,
  },
  waitingTitle: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.title,
    fontWeight: '800',
  },
  waitingSub: {
    color: Colors.textMuted,
    fontSize: FontSize.label,
    textAlign: 'center',
  },
  topOverlay: {
    position: 'absolute',
    top: 10,
    left: 10,
    right: 10,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  livePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    backgroundColor: 'rgba(0, 128, 105, 0.92)',
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: 6,
  },
  pulseDot: {
    width: 6,
    height: 6,
    borderRadius: 3,
    backgroundColor: Colors.accent,
  },
  liveText: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.caption,
    fontWeight: '800',
    letterSpacing: 0.5,
    fontFamily: Font.mono,
  },
  speedPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    backgroundColor: 'rgba(15, 23, 42, 0.85)',
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: 6,
    borderWidth: 1,
    borderColor: 'rgba(255,255,255,0.15)',
  },
  speedText: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.small,
    fontWeight: '800',
    fontFamily: Font.mono,
  },
  vehicleText: {
    marginLeft: 'auto',
    color: Colors.textOnPrimary,
    fontSize: FontSize.small,
    fontWeight: '800',
    backgroundColor: 'rgba(15, 23, 42, 0.85)',
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: 6,
    borderWidth: 1,
    borderColor: 'rgba(255,255,255,0.15)',
  },
  bottomControls: {
    position: 'absolute',
    bottom: 10,
    left: 10,
    right: 10,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  recenterBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    backgroundColor: Colors.surface,
    paddingHorizontal: 12,
    paddingVertical: 8,
    borderRadius: 8,
    elevation: 3,
    shadowColor: Colors.textPrimary,
    shadowOffset: { width: 0, height: 1 },
    shadowOpacity: 0.2,
    shadowRadius: 2,
  },
  controlDisabled: {
    opacity: 0.5,
  },
  recenterBtnText: {
    color: Colors.primary,
    fontSize: FontSize.small,
    fontWeight: '800',
    letterSpacing: 0.5,
  },
  navActionBtn: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 6,
    backgroundColor: Colors.primary,
    paddingVertical: 8,
    paddingHorizontal: 12,
    borderRadius: 8,
    elevation: 3,
  },
  navActionBtnText: {
    color: Colors.textOnPrimary,
    fontSize: FontSize.label,
    fontWeight: '800',
    letterSpacing: 0.5,
  },
});
