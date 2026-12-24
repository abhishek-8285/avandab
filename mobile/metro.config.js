const path = require('path');
const { getDefaultConfig } = require('expo/metro-config');

const config = getDefaultConfig(__dirname);

// Configure Metro to resolve export maps properly for sub-path packages like @posthog/core
config.resolver.unstable_enablePackageExports = true;

// expo-sqlite's web build imports wa-sqlite.wasm; Metro must ship it as an asset.
config.resolver.assetExts.push('wasm');

// expo-secure-store has no web implementation (empty object); use a
// localStorage shim on web so auth/session code keeps working in the browser.
const defaultResolveRequest = config.resolver.resolveRequest;
config.resolver.resolveRequest = (context, moduleName, platform) => {
  if (platform === 'web') {
    const shims = {
      'expo-secure-store': 'expo-secure-store',
      'expo-sqlite': 'expo-sqlite',
      'expo-file-system/legacy': 'expo-file-system-legacy',
    };
    if (shims[moduleName]) {
      return {
        type: 'sourceFile',
        filePath: path.join(__dirname, 'web-shims', `${shims[moduleName]}.js`),
      };
    }
  }
  return defaultResolveRequest
    ? defaultResolveRequest(context, moduleName, platform)
    : context.resolveRequest(context, moduleName, platform);
};

module.exports = config;
