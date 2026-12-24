import { teardownDriverSession } from '../src/services/sessionLifecycle';
import { Telemetry } from '../src/services/telemetry';
import { MQTT } from '../src/services/mqtt';
import { SyncEngine, stopNetworkWatcher } from '../src/services/syncEngine';
import { TripPoller } from '../src/services/tripPoller';
import { useSyncStore } from '../src/stores/syncStore';

jest.mock('../src/services/telemetry', () => ({
  Telemetry: { stopSessionTracking: jest.fn() },
}));
jest.mock('../src/services/mqtt', () => ({
  MQTT: { disconnect: jest.fn() },
}));
jest.mock('../src/services/syncEngine', () => ({
  SyncEngine: { stopAutoSync: jest.fn() },
  stopNetworkWatcher: jest.fn(),
}));
jest.mock('../src/services/tripPoller', () => ({
  TripPoller: { stop: jest.fn() },
}));

describe('teardownDriverSession', () => {
  test('stops every live listener/GPS task and resets sync status', () => {
    useSyncStore.setState({ status: 'error', pendingCount: 4, lastSyncAt: null });

    teardownDriverSession();

    expect(TripPoller.stop).toHaveBeenCalledTimes(1);
    expect(MQTT.disconnect).toHaveBeenCalledTimes(1);
    expect(Telemetry.stopSessionTracking).toHaveBeenCalledTimes(1);
    expect(SyncEngine.stopAutoSync).toHaveBeenCalledTimes(1);
    expect(stopNetworkWatcher).toHaveBeenCalledTimes(1);
    expect(useSyncStore.getState().status).toBe('online_synced');
    expect(useSyncStore.getState().pendingCount).toBe(0);
  });
});
