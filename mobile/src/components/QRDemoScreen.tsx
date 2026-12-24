import React, { useState, useEffect } from 'react';
import { View, Text, TextInput, TouchableOpacity, StyleSheet } from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import { StatusBar } from 'expo-status-bar';
import { CameraView, useCameraPermissions } from 'expo-camera';
import QRCode from 'react-native-qrcode-svg';
import { Colors, Font, Spacing, Radius, FontSize} from '../constants/theme';

type Tab = 'scan' | 'generate';

export function QRDemoScreen() {
  const [tab, setTab] = useState<Tab>('scan');
  const [perm, requestPerm] = useCameraPermissions();
  const [scanned, setScanned] = useState<string>('');
  const [value, setValue] = useState<string>('https://avandab.com');

  useEffect(() => {
    if (tab === 'scan' && !perm?.granted) requestPerm();
  }, [tab, perm?.granted, requestPerm]);

  const onScan = (e: { type: string; data: string }) => {
    if (e.type === 'qr') setScanned(e.data);
  };

  return (
    <SafeAreaView style={styles.container} edges={['top', 'left', 'right']}>
      <StatusBar style="light" />
      <View style={styles.header}>
        <Text style={styles.headerTitle} accessibilityRole="header">QR DEMO</Text>
      </View>

      <View style={styles.tabRow} accessibilityRole="tablist">
        {(['scan', 'generate'] as Tab[]).map((t) => (
          <TouchableOpacity
            key={t}
            style={[styles.tab, tab === t && styles.tabActive]}
            onPress={() => { setTab(t); setScanned(''); }}
            accessibilityRole="tab"
            accessibilityState={{ selected: tab === t }}
            accessibilityLabel={t === 'scan' ? 'Scan QR code' : 'Generate QR code'}
            hitSlop={{ top: 6, bottom: 6, left: 6, right: 6 }}
          >
            <Text style={[styles.tabText, tab === t && styles.tabTextActive]}>{t.toUpperCase()}</Text>
          </TouchableOpacity>
        ))}
      </View>

      {tab === 'scan' ? (
        <View style={styles.body}>
          {!perm?.granted ? (
            <View style={styles.card}>
              <Text style={styles.cardTitle}>CAMERA PERMISSION</Text>
              <Text style={styles.cardBody}>Grant camera access to scan QR codes.</Text>
              <TouchableOpacity style={styles.btn} onPress={() => requestPerm()} accessibilityRole="button" accessibilityLabel="Allow camera access" hitSlop={{ top: 8, bottom: 8, left: 8, right: 8 }}>
                <Text style={styles.btnText}>ALLOW CAMERA</Text>
              </TouchableOpacity>
            </View>
          ) : (
            <View style={styles.cameraWrap}>
              <CameraView style={StyleSheet.absoluteFill} facing="back" onBarcodeScanned={scanned ? undefined : onScan} accessibilityLabel="Camera preview for scanning QR codes" />
              <View style={styles.scanTarget} />
              <Text style={styles.scanHint}>Point camera at a QR code</Text>
            </View>
          )}
          {scanned !== '' && (
            <View style={styles.card}>
              <Text style={styles.cardTitle}>SCANNED</Text>
              <Text style={styles.scannedText} selectable numberOfLines={5} ellipsizeMode="tail" accessibilityLiveRegion="polite">{scanned}</Text>
              <TouchableOpacity style={styles.btn} onPress={() => setScanned('')} accessibilityRole="button" accessibilityLabel="Scan again" hitSlop={{ top: 8, bottom: 8, left: 8, right: 8 }}>
                <Text style={styles.btnText}>SCAN AGAIN</Text>
              </TouchableOpacity>
            </View>
          )}
        </View>
      ) : (
        <View style={styles.body}>
          <View style={styles.card}>
            <Text style={styles.cardTitle}>VALUE</Text>
            <TextInput
              style={styles.input}
              value={value}
              onChangeText={setValue}
              placeholder="e.g. https://avandab.com/trip/123"
              placeholderTextColor={Colors.textMuted}
              accessibilityLabel="QR code value"
              autoComplete="url"
              textContentType="URL"
              keyboardType="url"
              autoCapitalize="none"
              autoCorrect={false}
              returnKeyType="done"
            />
          </View>
          <View style={styles.qrCenter}>
            <View style={styles.qrBox}>
              <QRCode value={value || ' '} size={220} color={Colors.textPrimary} backgroundColor={Colors.surface} />
            </View>
            <Text style={styles.cardBody}>Scan this with another device</Text>
          </View>
        </View>
      )}
    </SafeAreaView>
  );
}

const styles = StyleSheet.create({
  container: { flex: 1, backgroundColor: Colors.background },
  header: { backgroundColor: Colors.chrome, paddingHorizontal: Spacing.lg, paddingVertical: Spacing.md },
  headerTitle: { color: Colors.textOnChrome, fontSize: FontSize.headingLarge, fontWeight: '900', letterSpacing: 2, fontFamily: Font.mono },
  tabRow: { flexDirection: 'row', backgroundColor: Colors.surface, borderBottomWidth: 1, borderBottomColor: Colors.borderLight },
  tab: { flex: 1, paddingVertical: Spacing.md, alignItems: 'center' },
  tabActive: { borderBottomWidth: 2, borderBottomColor: Colors.primary },
  tabText: { fontSize: FontSize.label, fontWeight: '700', color: Colors.textSecondary, letterSpacing: 1.5, fontFamily: Font.mono },
  tabTextActive: { color: Colors.primary, fontWeight: '800' },
  body: { flex: 1, padding: Spacing.lg, gap: Spacing.md },
  card: { backgroundColor: Colors.surface, borderRadius: Radius.md, padding: Spacing.lg, borderWidth: 1, borderColor: Colors.borderLight },
  cardTitle: { fontSize: FontSize.body, fontWeight: '800', color: Colors.textPrimary, letterSpacing: 1.5, fontFamily: Font.mono, marginBottom: 6 },
  cardBody: { fontSize: FontSize.body, color: Colors.textSecondary, lineHeight: 18 },
  btn: { backgroundColor: Colors.primary, paddingVertical: 12, borderRadius: Radius.sm, alignItems: 'center', marginTop: Spacing.md },
  btnText: { color: Colors.textOnPrimary, fontSize: FontSize.label, fontWeight: '800', letterSpacing: 1.5, fontFamily: Font.mono },
  cameraWrap: { height: 320, borderRadius: Radius.md, overflow: 'hidden', backgroundColor: Colors.chrome, justifyContent: 'center', alignItems: 'center' },
  scanTarget: { width: 200, height: 200, borderWidth: 2, borderColor: Colors.primary, borderRadius: Radius.sm },
  scanHint: { color: Colors.textOnPrimary, fontSize: FontSize.label, fontWeight: '800', letterSpacing: 1, marginTop: 12, fontFamily: Font.mono },
  scannedText: { fontSize: FontSize.body, color: Colors.textPrimary, fontFamily: Font.mono, flexWrap: 'wrap' },
  input: { backgroundColor: Colors.surfaceSecondary, borderWidth: 1, borderColor: Colors.border, borderRadius: Radius.sm, padding: 10, fontSize: FontSize.bodyLarge, color: Colors.textPrimary, fontFamily: Font.mono },
  qrCenter: { alignItems: 'center', gap: Spacing.md, marginTop: Spacing.md },
  qrBox: { padding: 16, backgroundColor: Colors.surface, borderRadius: Radius.md, borderWidth: 1, borderColor: Colors.borderLight },
});
