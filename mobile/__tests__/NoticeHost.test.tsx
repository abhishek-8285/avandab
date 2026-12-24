import React from 'react';
import { act, fireEvent, render } from '@testing-library/react-native';
import { NoticeHost } from '../src/components/system/NoticeHost';
import { useNoticeStore } from '../src/stores/noticeStore';

describe('NoticeHost', () => {
  beforeEach(() => {
    useNoticeStore.setState({ notices: [], confirms: [] });
  });

  afterEach(() => {
    jest.useRealTimers();
  });

  it('shows a notify toast and auto-dismisses it', () => {
    jest.useFakeTimers();
    const { getByText, queryByText } = render(<NoticeHost />);

    act(() => {
      useNoticeStore.getState().notify({ title: 'Saved', message: 'All good', tone: 'success' });
    });

    expect(getByText('Saved')).toBeTruthy();
    expect(getByText('All good')).toBeTruthy();

    act(() => {
      jest.advanceTimersByTime(4000);
    });

    expect(queryByText('Saved')).toBeNull();
  });

  it('queues a second notice instead of dropping it', () => {
    jest.useFakeTimers();
    const { getByText, queryByText } = render(<NoticeHost />);

    act(() => {
      useNoticeStore.getState().notify({ title: 'First' });
      useNoticeStore.getState().notify({ title: 'Second' });
    });

    expect(getByText('First')).toBeTruthy();
    expect(queryByText('Second')).toBeNull();

    act(() => {
      jest.advanceTimersByTime(4000);
    });

    expect(getByText('Second')).toBeTruthy();
  });

  it('resolves a confirm request true when confirmed', async () => {
    const { getByText, queryByText } = render(<NoticeHost />);
    let answer: Promise<boolean> | undefined;

    act(() => {
      answer = useNoticeStore.getState().confirm({
        title: 'Remove receipt?',
        message: 'Remove the attached receipt photo?',
        confirmLabel: 'Remove',
        cancelLabel: 'Cancel',
        destructive: true,
      });
    });

    expect(getByText('Remove receipt?')).toBeTruthy();
    fireEvent.press(getByText('Remove'));

    await expect(answer!).resolves.toBe(true);
    expect(queryByText('Remove receipt?')).toBeNull();
  });

  it('resolves a confirm request false when cancelled', async () => {
    const { getByText } = render(<NoticeHost />);
    let answer: Promise<boolean> | undefined;

    act(() => {
      answer = useNoticeStore.getState().confirm({ title: 'Sign out?', confirmLabel: 'Sign Out' });
    });

    fireEvent.press(getByText('Cancel'));

    await expect(answer!).resolves.toBe(false);
  });
});
