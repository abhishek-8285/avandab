// Web shim for expo-secure-store (its web build is a no-op object, so every
// call throws). localStorage is the closest browser equivalent; keys keep the
// same names the native code passes. Aliased in metro.config.js for web only.
const hasStorage = () => typeof localStorage !== 'undefined';

export async function isAvailableAsync() {
  return hasStorage();
}

export async function getItemAsync(key) {
  return hasStorage() ? localStorage.getItem(key) : null;
}

export async function setItemAsync(key, value) {
  if (hasStorage()) localStorage.setItem(key, value);
}

export async function deleteItemAsync(key) {
  if (hasStorage()) localStorage.removeItem(key);
}

export function getItem(key) {
  return hasStorage() ? localStorage.getItem(key) : null;
}

export function setItem(key, value) {
  if (hasStorage()) localStorage.setItem(key, value);
}

export function canUseBiometricAuthentication() {
  return false;
}
