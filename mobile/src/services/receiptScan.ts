// ML Kit OCR adapter + expense parsing reuse from speech.ts.
import { getApiBaseURL } from '../constants/network';
import { apiFetch } from './apiClient';
import { buildExpenseDraft, parseExpenseUtterance, ParsedExpense } from './speech';
import { filePart } from './formDataFile';

export interface ReceiptOcrProvider {
  extractText(imageUri: string): Promise<string>;
}

export class NoOpReceiptOcrProvider implements ReceiptOcrProvider {
  async extractText(_imageUri: string): Promise<string> {
    throw new Error('OCR_PROVIDER_UNAVAILABLE');
  }
}

/** Calls the driver receipt-OCR endpoint; the server owns the OCR vendor. */
export class ServerReceiptOcrProvider implements ReceiptOcrProvider {
  constructor(private readonly token: string | null) {}

  async extractText(imageUri: string): Promise<string> {
    if (!this.token) throw new Error('OCR_PROVIDER_UNAVAILABLE');
    const form = new FormData();
    form.append('file', await filePart(imageUri));
    const res = await apiFetch(`${getApiBaseURL()}/api/v1/drivers/me/receipt-ocr`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${this.token}` },
      body: form,
    });
    if (!res.ok) throw new Error(`OCR failed (HTTP ${res.status})`);
    const json = await res.json();
    return typeof json.text === 'string' ? json.text : '';
  }
}

// Receipt OCR output is multi-line; parser expects single-line utterance text
export function normalizeReceiptText(text: string): string {
  return text.replace(/\s+/g, ' ').trim();
}

export async function scanReceipt(
  imageUri: string,
  provider: ReceiptOcrProvider
): Promise<ParsedExpense> {
  const rawText = await provider.extractText(imageUri);
  return parseExpenseUtterance(normalizeReceiptText(rawText));
}

export function buildExpenseFromReceipt(text: string, tripId: string, now?: Date) {
  return buildExpenseDraft(normalizeReceiptText(text), tripId, now);
}
