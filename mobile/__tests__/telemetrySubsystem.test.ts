import { filterLocationFrame } from '../src/features/telemetry/location/locationFilter';

describe('Telemetry Subsystem', () => {
  describe('Location Filtering', () => {
    it('accepts valid Mumbai coordinate frame', () => {
      const res = filterLocationFrame({
        latitude: 19.076,
        longitude: 72.8777,
        accuracy: 8,
        speed: 12, // ~43 km/h
        heading: 180,
        timestamp: Date.now(),
      });
      expect(res.accepted).toBe(true);
    });

    it('rejects 0,0 uncalibrated coordinate frame', () => {
      const res = filterLocationFrame({
        latitude: 0,
        longitude: 0,
        accuracy: 10,
        speed: 0,
        heading: 0,
        timestamp: Date.now(),
      });
      expect(res.accepted).toBe(false);
      expect(res.reason).toContain('Zero-island');
    });

    it('rejects poor accuracy (> 100m error)', () => {
      const res = filterLocationFrame({
        latitude: 19.076,
        longitude: 72.8777,
        accuracy: 150,
        speed: 5,
        heading: 90,
        timestamp: Date.now(),
      });
      expect(res.accepted).toBe(false);
      expect(res.reason).toContain('Poor GPS accuracy');
    });

    it('rejects impossible speed spike (> 160 km/h for truck)', () => {
      const res = filterLocationFrame({
        latitude: 19.076,
        longitude: 72.8777,
        accuracy: 10,
        speed: 60, // 216 km/h
        heading: 90,
        timestamp: Date.now(),
      });
      expect(res.accepted).toBe(false);
      expect(res.reason).toContain('speed spike');
    });
  });
});
