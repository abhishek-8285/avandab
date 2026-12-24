// Coverage strengthening for VoiceAnnouncement (was ~40% stmts / 20% funcs):
// enabled toggle, all three locales, advance amount spoken only when known,
// locale override + store fallback, SOS variants, and speech error paths.
import * as Speech from 'expo-speech';
import { VoiceAnnouncement } from '../src/services/voiceAnnouncement';
import { useLanguageStore } from '../src/stores/languageStore';

jest.mock('expo-speech', () => ({
  stop: jest.fn().mockResolvedValue(undefined),
  speak: jest.fn(),
}));

const speech = Speech as unknown as { stop: jest.Mock; speak: jest.Mock };

const lastSpoken = () => speech.speak.mock.calls[speech.speak.mock.calls.length - 1];

describe('VoiceAnnouncement', () => {
  beforeEach(() => {
    VoiceAnnouncement.setEnabled(true);
    useLanguageStore.setState({ locale: 'hi' });
    speech.stop.mockResolvedValue(undefined);
  });

  test('setEnabled toggles announcements off and back on', async () => {
    VoiceAnnouncement.setEnabled(false);
    expect(VoiceAnnouncement.isEnabled()).toBe(false);

    await VoiceAnnouncement.announceDispatch({ tripNumber: 'T1', origin: 'Pune', destination: 'Mumbai' });
    await VoiceAnnouncement.announceSOS();

    expect(speech.speak).not.toHaveBeenCalled();
    expect(speech.stop).not.toHaveBeenCalled();

    VoiceAnnouncement.setEnabled(true);
    expect(VoiceAnnouncement.isEnabled()).toBe(true);
  });

  test('Hindi dispatch with advance speaks Hindi text and amount', async () => {
    await VoiceAnnouncement.announceDispatch({
      tripNumber: 'T1',
      origin: 'Pune',
      destination: 'Mumbai',
      advanceAmount: 1500,
    });

    const [text, options] = lastSpoken();
    expect(text).toContain('नया ट्रिप असाइन हुआ।');
    expect(text).toContain('Pune से Mumbai');
    expect(text).toContain('ड्राइवर एडवांस ₹1500');
    expect(options).toMatchObject({ language: 'hi-IN', pitch: 1.0, rate: 0.95 });
    expect(speech.stop.mock.invocationCallOrder[0]).toBeLessThan(speech.speak.mock.invocationCallOrder[0]);
  });

  test('Hindi dispatch without advance never speaks a fabricated amount', async () => {
    await VoiceAnnouncement.announceDispatch({ tripNumber: 'T1', origin: 'Pune', destination: 'Mumbai' });

    const [text] = lastSpoken();
    expect(text).not.toContain('₹');
    expect(text).not.toContain('एडवांस');
  });

  test('Marathi dispatch speaks Marathi text and advance', async () => {
    useLanguageStore.setState({ locale: 'mr' });

    await VoiceAnnouncement.announceDispatch({
      tripNumber: 'T2',
      origin: 'Nashik',
      destination: 'Pune',
      advanceAmount: 700,
    });

    const [text, options] = lastSpoken();
    expect(text).toContain('नवीन ट्रिप लोड प्राप्त झाले।');
    expect(text).toContain('Nashik ते Pune');
    expect(text).toContain('ऍडव्हान्स ₹700');
    expect(options.language).toBe('mr-IN');
  });

  test('English dispatch speaks English text and advance', async () => {
    useLanguageStore.setState({ locale: 'en' });

    await VoiceAnnouncement.announceDispatch({
      tripNumber: 'T3',
      origin: 'Delhi',
      destination: 'Jaipur',
      advanceAmount: 250,
    });

    const [text, options] = lastSpoken();
    expect(text).toContain('New trip assigned. From Delhi to Jaipur.');
    expect(text).toContain('Advance 250 rupees.');
    expect(options.language).toBe('en-IN');
  });

  test('explicit locale overrides the store, and empty store falls back to Hindi', async () => {
    useLanguageStore.setState({ locale: 'hi' });
    await VoiceAnnouncement.announceDispatch({
      tripNumber: 'T4',
      origin: 'A',
      destination: 'B',
      locale: 'en',
    });
    expect(lastSpoken()[1].language).toBe('en-IN');

    useLanguageStore.setState({ locale: '' as never });
    await VoiceAnnouncement.announceDispatch({ tripNumber: 'T5', origin: 'A', destination: 'B' });
    expect(lastSpoken()[1].language).toBe('hi-IN');
  });

  test('dispatch speech failure is swallowed', async () => {
    speech.stop.mockRejectedValueOnce(new Error('tts engine died'));

    await expect(
      VoiceAnnouncement.announceDispatch({ tripNumber: 'T6', origin: 'A', destination: 'B' })
    ).resolves.toBeUndefined();
    expect(speech.speak).not.toHaveBeenCalled();
  });

  test('SOS defaults to Hindi when locale is unknown', async () => {
    useLanguageStore.setState({ locale: '' as never });

    await VoiceAnnouncement.announceSOS();

    const [text, options] = lastSpoken();
    expect(text).toContain('इमरजेंसी अलार्म भेज दिया गया है।');
    expect(options).toMatchObject({ language: 'hi-IN', pitch: 1.05, rate: 1.0 });
  });

  test('SOS speaks Marathi, English, and honours an explicit locale', async () => {
    useLanguageStore.setState({ locale: 'mr' });
    await VoiceAnnouncement.announceSOS();
    expect(lastSpoken()[0]).toContain('आपत्कालीन अलार्म पाठवला गेला आहे.');
    expect(lastSpoken()[1].language).toBe('mr-IN');

    useLanguageStore.setState({ locale: 'hi' });
    await VoiceAnnouncement.announceSOS('en');
    expect(lastSpoken()[0]).toBe('Emergency SOS sent. Control room alerted.');
    expect(lastSpoken()[1].language).toBe('en-IN');
  });

  test('SOS speech failure is swallowed', async () => {
    speech.stop.mockRejectedValueOnce(new Error('no tts'));

    await expect(VoiceAnnouncement.announceSOS()).resolves.toBeUndefined();
    expect(speech.speak).not.toHaveBeenCalled();
  });

  test('stop() stops speech and swallows stop failures', async () => {
    await VoiceAnnouncement.stop();
    expect(speech.stop).toHaveBeenCalledTimes(1);

    speech.stop.mockRejectedValueOnce(new Error('already stopped'));
    await expect(VoiceAnnouncement.stop()).resolves.toBeUndefined();
  });
});
