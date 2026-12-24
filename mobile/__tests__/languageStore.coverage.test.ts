// Coverage strengthening for languageStore (was ~44% stmts / 0% branches):
// setLanguage propagates to i18n, loadLanguage restores a saved locale, keeps
// the current one when nothing is saved, and survives storage failures.
import AsyncStorage from '@react-native-async-storage/async-storage';
import { useLanguageStore } from '../src/stores/languageStore';
import { getLocale, setLocale } from '../src/i18n';

const storage = AsyncStorage as unknown as {
  getItem: jest.Mock;
  setItem: jest.Mock;
};

describe('languageStore', () => {
  beforeEach(async () => {
    await AsyncStorage.clear();
    setLocale('en');
    useLanguageStore.setState({ locale: 'en' });
  });

  test('setLanguage updates both the store and the i18n locale', async () => {
    await useLanguageStore.getState().setLanguage('mr');

    expect(useLanguageStore.getState().locale).toBe('mr');
    expect(getLocale()).toBe('mr');
  });

  test('loadLanguage restores a persisted locale', async () => {
    await storage.setItem('@avandab_language', 'hi');

    await useLanguageStore.getState().loadLanguage();

    expect(useLanguageStore.getState().locale).toBe('hi');
    expect(getLocale()).toBe('hi');
  });

  test('loadLanguage leaves the current locale when nothing is persisted', async () => {
    await useLanguageStore.getState().setLanguage('ta');
    storage.getItem.mockResolvedValueOnce(null);

    await useLanguageStore.getState().loadLanguage();

    expect(useLanguageStore.getState().locale).toBe('ta');
    expect(getLocale()).toBe('ta');
  });

  test('loadLanguage swallows storage failures and keeps the current locale', async () => {
    await useLanguageStore.getState().setLanguage('gu');
    storage.getItem.mockRejectedValueOnce(new Error('storage unavailable'));

    await expect(useLanguageStore.getState().loadLanguage()).resolves.toBeUndefined();

    expect(useLanguageStore.getState().locale).toBe('gu');
    expect(getLocale()).toBe('gu');
  });
});
