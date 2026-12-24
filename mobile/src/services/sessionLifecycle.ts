import { Telemetry } from './telemetry';
import { MQTT } from './mqtt';
import { SyncEngine, stopNetworkWatcher } from './syncEngine';
import { TripPoller } from './tripPoller';
import { useSyncStore } from '../stores/syncStore';

// Single teardown for every logout path (button or 401 expiry): stop live
// listeners and background tracking so nothing keeps running off-session.
export function teardownDriverSession(): void {
  TripPoller.stop();
  MQTT.disconnect();
  Telemetry.stopSessionTracking();
  SyncEngine.stopAutoSync();
  stopNetworkWatcher();
  useSyncStore.getState().markSynced();
  useSyncStore.getState().setPendingCount(0);
}
