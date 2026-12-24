// Battery level 0-100, or null when the platform refuses (expo-battery absence
// / emulator quirk must never break a GPS fix). Lives in its own module so
// telemetry.ts and backgroundLocation.ts don't form a require cycle.
export async function readBatteryPct(): Promise<number | null> {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports -- optional native module; a static import would break builds without it
    const Battery = require('expo-battery');
    if (Battery && typeof Battery.getBatteryLevelAsync === 'function') {
      const lvl = await Battery.getBatteryLevelAsync();
      if (typeof lvl === 'number' && lvl >= 0 && lvl <= 1) {
        return Math.round(lvl * 100);
      }
    }
    return null;
  } catch {
    return null;
  }
}
