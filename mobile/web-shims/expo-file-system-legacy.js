// Web shim for expo-file-system/legacy. The SDK 57 web build does not provide
// the legacy API, but the document-upload pipeline (capture -> hash -> queue)
// uses it. Browser equivalents: fetch() for read-only URIs (blob:/content:)
// and localStorage for written files. Aliased in metro.config.js for web.
const blobCache = new Map();
const WRITTEN_PREFIX = 'file:///documents/';
const storageKey = (uri) => `avandab_fs:${uri}`;

export const EncodingType = { UTF8: 'utf8', Base64: 'base64' };
export const documentDirectory = WRITTEN_PREFIX;
export const cacheDirectory = 'file:///cache/';

async function loadBlob(uri) {
  if (blobCache.has(uri)) return blobCache.get(uri);
  const res = await fetch(uri);
  if (!res.ok) throw new Error(`cannot read ${uri}: HTTP ${res.status}`);
  const blob = await res.blob();
  blobCache.set(uri, blob);
  return blob;
}

function blobToBase64(blob) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result || '').split(',')[1] || '');
    reader.onerror = () => reject(reader.error || new Error('read failed'));
    reader.readAsDataURL(blob);
  });
}

export async function getInfoAsync(uri) {
  if (uri.startsWith(WRITTEN_PREFIX)) {
    const value = localStorage.getItem(storageKey(uri));
    return value == null
      ? { exists: false, uri, isDirectory: false }
      : { exists: true, uri, isDirectory: false, size: value.length };
  }
  try {
    const blob = await loadBlob(uri);
    return { exists: true, uri, isDirectory: false, size: blob.size };
  } catch {
    return { exists: false, uri, isDirectory: false };
  }
}

export async function readAsStringAsync(uri, options) {
  const blob = uri.startsWith(WRITTEN_PREFIX)
    ? new Blob([localStorage.getItem(storageKey(uri)) ?? ''])
    : await loadBlob(uri);
  if (options && options.encoding === EncodingType.Base64) {
    return blobToBase64(blob);
  }
  return blob.text();
}

export async function writeAsStringAsync(uri, content) {
  localStorage.setItem(storageKey(uri), content);
}

export async function makeDirectoryAsync() {
  // Directories do not exist in the browser shim.
}

export async function deleteAsync(uri) {
  localStorage.removeItem(storageKey(uri));
  blobCache.delete(uri);
}
