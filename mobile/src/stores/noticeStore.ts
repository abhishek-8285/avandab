import { create } from 'zustand';

export type NoticeTone = 'success' | 'warning' | 'danger' | 'info';

export interface NoticeInput {
  title: string;
  message?: string;
  tone?: NoticeTone;
}

export interface ConfirmInput {
  title: string;
  message?: string;
  confirmLabel?: string;
  cancelLabel?: string;
  destructive?: boolean;
}

export interface Notice {
  id: number;
  title: string;
  message?: string;
  tone: NoticeTone;
}

export interface ConfirmRequest {
  id: number;
  title: string;
  message?: string;
  confirmLabel: string;
  cancelLabel: string;
  destructive: boolean;
}

interface PendingConfirm extends ConfirmRequest {
  resolve: (ok: boolean) => void;
}

interface NoticeState {
  notices: Notice[];
  confirms: PendingConfirm[];
  notify: (input: NoticeInput) => void;
  confirm: (input: ConfirmInput) => Promise<boolean>;
  dismissNotice: () => void;
  resolveConfirm: (ok: boolean) => void;
}

let nextId = 1;

export const useNoticeStore = create<NoticeState>((set, get) => ({
  notices: [],
  confirms: [],

  notify: ({ title, message, tone = 'info' }) =>
    set((state) => ({ notices: [...state.notices, { id: nextId++, title, message, tone }] })),

  confirm: (input) =>
    new Promise<boolean>((resolve) => {
      set((state) => ({
        confirms: [
          ...state.confirms,
          {
            id: nextId++,
            title: input.title,
            message: input.message,
            confirmLabel: input.confirmLabel ?? 'Confirm',
            cancelLabel: input.cancelLabel ?? 'Cancel',
            destructive: input.destructive ?? false,
            resolve,
          },
        ],
      }));
    }),

  dismissNotice: () => set((state) => ({ notices: state.notices.slice(1) })),

  resolveConfirm: (ok) => {
    const [current, ...rest] = get().confirms;
    set({ confirms: rest });
    current?.resolve(ok);
  },
}));

// Imperative helpers for screens: the host owns rendering, callers never need
// to subscribe to the store.
export const notify = (input: NoticeInput) => useNoticeStore.getState().notify(input);
export const confirm = (input: ConfirmInput) => useNoticeStore.getState().confirm(input);
