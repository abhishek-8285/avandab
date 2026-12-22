module.exports = {
  preset: 'jest-expo',
  setupFilesAfterEnv: ['<rootDir>/jest/setup.ts'],
  transformIgnorePatterns: [
    'node_modules/(?!((jest-)?react-native|@react-native(-community)?|expo(nent)?|@expo(nent)?/.*|@expo-google-fonts/.*|react-navigation|@react-navigation/.*|@sentry/react-native|native-base|react-native-svg|mqtt))',
  ],
  // Whole app, not just the domain dirs: a gate that skips App.tsx and every
  // screen measures nothing a user touches. Baseline is the honest 2026-12
  // number; it may only ratchet up.
  collectCoverageFrom: [
    'App.tsx',
    'src/**/*.{ts,tsx}',
    '!src/**/*.test.ts',
    '!src/types/**',
  ],
  // Animated-component suites need >5s under parallel+instrumented runs.
  testTimeout: 15000,
  coverageThreshold: {
    global: {
      branches: 40,
      functions: 38,
      lines: 50,
      statements: 50,
    },
  },
};
