// Locale integrity gate: every locale must expose the same key set as en.json.
// Guards against translation drift when any file gains or loses keys.
import en from '../src/locales/en.json';
import hi from '../src/locales/hi.json';
import kn from '../src/locales/kn.json';
import te from '../src/locales/te.json';
import gu from '../src/locales/gu.json';
import ta from '../src/locales/ta.json';
import mr from '../src/locales/mr.json';

type Nested = Record<string, unknown>;

function flatten(obj: Nested, prefix = ''): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [key, value] of Object.entries(obj)) {
    const path = prefix ? `${prefix}.${key}` : key;
    if (value && typeof value === 'object') {
      Object.assign(out, flatten(value as Nested, path));
    } else {
      out[path] = String(value);
    }
  }
  return out;
}

const enFlat = flatten(en as Nested);

// Native script each locale must actually use (anti copy-paste check).
const locales: [string, Nested, RegExp][] = [
  ['hi', hi as Nested, /[\u0900-\u097F]/],
  ['kn', kn as Nested, /[\u0C80-\u0CFF]/],
  ['te', te as Nested, /[\u0C00-\u0C7F]/],
  ['gu', gu as Nested, /[\u0A80-\u0AFF]/],
  ['ta', ta as Nested, /[\u0B80-\u0BFF]/],
  ['mr', mr as Nested, /[\u0900-\u097F]/],
];

describe.each(locales)('Locale parity (en ⇄ %s)', (code, raw) => {
  const flat = flatten(raw);

  it('has exactly the same key set as en.json', () => {
    const missing = Object.keys(enFlat).filter((k) => !(k in flat));
    const extra = Object.keys(flat).filter((k) => !(k in enFlat));
    if (missing.length > 0 || extra.length > 0) {
      throw new Error(
        `${code}.json missing ${missing.length} key(s):\n  ${missing.join('\n  ')}` +
          (extra.length > 0 ? `\n${code}.json has ${extra.length} extra key(s):\n  ${extra.join('\n  ')}` : '')
      );
    }
    expect({ missing, extra }).toEqual({ missing: [], extra: [] });
  });

  it('every value is a non-empty string', () => {
    const empties = Object.entries(flat)
      .filter(([, v]) => typeof v !== 'string' || v.trim().length === 0)
      .map(([k]) => k);
    expect(empties).toEqual([]);
  });

  it('translations genuinely use the locale script', () => {
    const values = Object.values(flat);
    const nativeCount = values.filter((v) => locales.find(([c]) => c === code)![2].test(v)).length;
    // Wholesale English copy-paste would push this to ~0; real translations
    // cover nearly every string, so require a strong majority.
    expect(nativeCount).toBeGreaterThanOrEqual(Math.floor(values.length * 0.8));
  });

  it('interpolation placeholders match en.json per key', () => {
    const placeholderRe = /\{\{(\w+)\}\}/g;
    const mismatches: string[] = [];
    for (const key of Object.keys(enFlat)) {
      const enP = (enFlat[key].match(placeholderRe) ?? []).sort();
      const locP = ((flat[key] ?? '').match(placeholderRe) ?? []).sort();
      if (JSON.stringify(enP) !== JSON.stringify(locP)) mismatches.push(key);
    }
    if (mismatches.length > 0) {
      throw new Error(`Placeholder mismatch for key(s):\n  ${mismatches.join('\n  ')}`);
    }
    expect(mismatches).toEqual([]);
  });
});
