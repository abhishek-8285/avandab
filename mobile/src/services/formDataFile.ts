import { File as ExpoFile } from 'expo-file-system';

/**
 * Multipart file part for both platforms.
 * - native: expo-file-system's File implements Blob (name/type/bytes), which
 *   SDK 57's fetch encoder understands.
 * - web: that File is a stub (its constructor throws) and browser FormData
 *   only accepts a real Blob, so resolve the browser URI (blob:/data:) first.
 * Legacy `{ uri, name, type }` objects are rejected by SDK 57 fetch
 * ("Unsupported FormDataPart implementation").
 */
export async function filePart(uri: string): Promise<Blob> {
  try {
    // Native: expo-file-system's File implements Blob.
    return new ExpoFile(uri);
  } catch {
    // Web: the File constructor is a stub that throws; browser FormData needs
    // a real Blob, so resolve the browser URI (blob:/data:) to bytes.
    const response = await fetch(uri);
    if (!response.ok) throw new Error(`Cannot read file (HTTP ${response.status})`);
    const blob = await response.blob();
    const BrowserFile = (globalThis as { File?: new (parts: Blob[], name: string, opts?: { type?: string }) => Blob }).File;
    return BrowserFile ? new BrowserFile([blob], 'document.jpg', { type: blob.type || 'image/jpeg' }) : blob;
  }
}
