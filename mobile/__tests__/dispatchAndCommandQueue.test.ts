import { generateCommandId } from '../src/core/sync/idempotency';
import { CommandQueue, commandQueue } from '../src/core/sync/commandQueue';
import { commandProcessor } from '../src/core/sync/commandProcessor';

describe('Dispatch & Offline Command Pipeline', () => {
  describe('Idempotency Key Generator', () => {
    it('generates unique prefixed command IDs', () => {
      const id1 = generateCommandId('accept');
      const id2 = generateCommandId('accept');
      expect(id1.startsWith('accept_')).toBe(true);
      expect(id2.startsWith('accept_')).toBe(true);
      expect(id1).not.toBe(id2);
    });
  });

  describe('Durable Command Queue', () => {
    it('enqueues command with PENDING state', async () => {
      const queue = new CommandQueue();
      const cmd = await queue.enqueueCommand('START_TRIP', { trip_id: 'trip-1' });

      expect(cmd.type).toBe('START_TRIP');
      expect(cmd.state).toBe('PENDING');
      expect(cmd.payload.trip_id).toBe('trip-1');
      expect(cmd.commandId).toBeDefined();
    });

    it('updates command state to SYNCED with response data', async () => {
      const queue = new CommandQueue();
      const cmd = await queue.enqueueCommand('COMPLETE_TRIP', { trip_id: 'trip-2' });

      await queue.updateCommandState(cmd.commandId, 'SYNCED', {
        response: { success: true, trip_state: 'delivered' },
      });

      const list = await queue.getCommands();
      const found = list.find((c) => c.commandId === cmd.commandId);
      expect(found?.state).toBe('SYNCED');
      expect(found?.response?.trip_state).toBe('delivered');
    });

    it('returns only pending commands for sync processor', async () => {
      const queue = new CommandQueue();
      const pendingList = await queue.getPendingCommands();
      pendingList.forEach((c) => {
        expect(['PENDING', 'SYNCING']).toContain(c.state);
      });
    });

    it('routes ACCEPT_OFFER to the driver commands endpoint with the offer payload', async () => {
      const fetchMock = jest.fn().mockResolvedValue({ ok: true, json: async () => ({ success: true }) });
      const originalFetch = global.fetch;
      global.fetch = fetchMock as unknown as typeof fetch;

      try {
        await commandQueue.saveCommands([]);
        const cmd = await commandQueue.enqueueCommand('ACCEPT_OFFER', { offer_id: 'offer-1' });
        await commandProcessor.flush('tok');

        expect(fetchMock).toHaveBeenCalledTimes(1);
        const [url, init] = fetchMock.mock.calls[0];
        expect(String(url)).toContain('/api/v1/drivers/me/commands');
        expect(init.method).toBe('POST');
        const body = JSON.parse(init.body);
        expect(body.command_id).toBe(cmd.commandId);
        expect(body.type).toBe('ACCEPT_OFFER');
        expect(body.payload).toEqual(expect.objectContaining({ offer_id: 'offer-1' }));
      } finally {
        global.fetch = originalFetch;
      }
    });

    it('routes trip stage commands to the driver commands endpoint', async () => {
      const fetchMock = jest.fn().mockResolvedValue({ ok: true, json: async () => ({ success: true }) });
      const originalFetch = global.fetch;
      global.fetch = fetchMock as unknown as typeof fetch;

      try {
        await commandQueue.saveCommands([]);
        const cmd = await commandQueue.enqueueCommand('IN_TRANSIT', { trip_id: 'trip-1' });
        await commandProcessor.flush('tok');

        const [url, init] = fetchMock.mock.calls[0];
        expect(String(url)).toContain('/api/v1/drivers/me/commands');
        const body = JSON.parse(init.body);
        expect(body.command_id).toBe(cmd.commandId);
        expect(body.type).toBe('IN_TRANSIT');
        expect(body.payload).toEqual(expect.objectContaining({ trip_id: 'trip-1' }));
      } finally {
        global.fetch = originalFetch;
      }
    });
  });
});
