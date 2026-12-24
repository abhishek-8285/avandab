import React from 'react';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import { useDocumentUpload } from '../src/features/document-upload/hooks/useDocumentUpload';
import {
  DocumentVaultScreen,
  latestTaskForCategory,
} from '../src/features/document-upload/screens/DocumentVaultScreen';
import { DocumentUploadTask } from '../src/features/document-upload/types/document';
import { useNoticeStore } from '../src/stores/noticeStore';

jest.mock('../src/features/document-upload/hooks/useDocumentUpload', () => ({
  useDocumentUpload: jest.fn(),
}));

const mockedHook = useDocumentUpload as jest.MockedFunction<typeof useDocumentUpload>;

function task(overrides: Partial<DocumentUploadTask>): DocumentUploadTask {
  return {
    id: 'task_1',
    documentCategory: 'dl_front',
    localUri: 'file:///tmp/dl.jpg',
    mimeType: 'image/jpeg',
    fileSizeBytes: 2048,
    clientSha256: 'abc',
    state: 'COMPLETE',
    retryCount: 0,
    maxRetries: 3,
    progressPct: 100,
    createdAt: 1,
    updatedAt: 1,
    ...overrides,
  };
}

describe('DocumentVaultScreen', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockedHook.mockReturnValue({
      tasks: [],
      busy: false,
      initiateUpload: jest.fn().mockResolvedValue(null),
      refreshTasks: jest.fn(),
    });
  });

  it('renders one upload card per document category', () => {
    const { getByText } = render(<DocumentVaultScreen onBack={jest.fn()} />);
    expect(getByText('Driving Licence (Front)')).toBeTruthy();
    expect(getByText('Vehicle Insurance')).toBeTruthy();
    expect(getByText('PUC Certificate')).toBeTruthy();
  });

  it('passes the tapped category and source to the upload hook', () => {
    const initiateUpload = jest.fn().mockResolvedValue(null);
    mockedHook.mockReturnValue({ tasks: [], busy: false, initiateUpload, refreshTasks: jest.fn() });

    const { getAllByText } = render(<DocumentVaultScreen onBack={jest.fn()} />);
    fireEvent.press(getAllByText('Camera Scan')[0]);

    expect(initiateUpload).toHaveBeenCalledWith('dl_front', 'camera');
  });

  it('surfaces upload errors to the driver instead of swallowing them', async () => {
    const notifySpy = jest.spyOn(useNoticeStore.getState(), 'notify').mockImplementation(() => {});
    mockedHook.mockReturnValue({
      tasks: [],
      busy: false,
      initiateUpload: jest.fn().mockRejectedValue(new Error('File exceeds 15MB limit')),
      refreshTasks: jest.fn(),
    });

    const { getAllByText } = render(<DocumentVaultScreen onBack={jest.fn()} />);
    fireEvent.press(getAllByText('Upload File')[0]);

    await waitFor(() =>
      expect(notifySpy).toHaveBeenCalledWith({
        title: 'Upload failed',
        message: 'File exceeds 15MB limit',
        tone: 'danger',
      })
    );
  });

  it('shows only the newest task per category', () => {
    const older = task({ id: 'a', state: 'REJECTED', updatedAt: 10 });
    const newest = task({ id: 'b', state: 'COMPLETE', updatedAt: 20 });
    const otherCategory = task({ id: 'c', documentCategory: 'pan_card', updatedAt: 30 });

    expect(latestTaskForCategory([older, newest, otherCategory], 'dl_front')).toBe(newest);
    expect(latestTaskForCategory([], 'dl_front')).toBeUndefined();
  });
});
