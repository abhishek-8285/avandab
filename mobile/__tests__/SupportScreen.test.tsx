import React from 'react';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import { SupportScreen } from '../src/components/SupportScreen';
import { useAuthStore } from '../src/stores/authStore';
import { useNoticeStore } from '../src/stores/noticeStore';

const fetchMock = jest.fn();
const originalFetch = global.fetch;

function jsonRes(body: unknown, ok = true) {
  return { ok, status: ok ? 200 : 500, json: async () => body };
}

beforeEach(() => {
  jest.clearAllMocks();
  global.fetch = fetchMock as unknown as typeof fetch;
  useAuthStore.setState({ token: 'test-token' });
});

afterAll(() => {
  global.fetch = originalFetch;
});

describe('SupportScreen', () => {
  it('lists my tickets from the driver endpoint', async () => {
    fetchMock.mockResolvedValueOnce(
      jsonRes({ tickets: [{ ticket: 'T-1', subject: 'Settlement delay', status: 'pending' }] })
    );

    const { getByText } = render(<SupportScreen onBack={jest.fn()} />);

    await waitFor(() => expect(getByText('Settlement delay')).toBeTruthy());
    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/drivers/me/support/tickets'),
      expect.objectContaining({ headers: expect.objectContaining({ Authorization: 'Bearer test-token' }) })
    );
  });

  it('creates a ticket and refreshes the list', async () => {
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    fetchMock
      .mockResolvedValueOnce(jsonRes({ tickets: [] }))
      .mockResolvedValueOnce(jsonRes({ success: true, ticket: 'TKT-42' }))
      .mockResolvedValueOnce(
        jsonRes({ tickets: [{ ticket: 'TKT-42', subject: 'Advance missing', status: 'pending' }] })
      );

    const { getByLabelText, getByText } = render(<SupportScreen onBack={jest.fn()} />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));

    fireEvent.changeText(getByLabelText('SUBJECT'), 'Advance missing');
    fireEvent.changeText(getByLabelText('MESSAGE'), 'Advance not credited');
    fireEvent.press(getByLabelText('Submit request'));

    await waitFor(() => expect(getByText('Advance missing')).toBeTruthy());
    const [, init] = fetchMock.mock.calls[1];
    expect(init.method).toBe('POST');
    expect(JSON.parse(init.body)).toEqual({
      subject: 'Advance missing',
      category: 'general',
      message: 'Advance not credited',
    });
    expect(notifySpy).toHaveBeenCalledWith(
      expect.objectContaining({ title: 'Request submitted', message: 'Ticket TKT-42', tone: 'success' })
    );
  });

  it('does not submit an empty request', async () => {
    fetchMock.mockResolvedValueOnce(jsonRes({ tickets: [] }));
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});

    const { getByLabelText } = render(<SupportScreen onBack={jest.fn()} />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));

    fireEvent.press(getByLabelText('Submit request'));

    expect(notifySpy).toHaveBeenCalledWith({
      title: 'Missing details',
      message: 'Add a subject and a message.',
      tone: 'warning',
    });
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });
});
