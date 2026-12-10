import { createContext, useContext } from 'react';
import { createStore } from 'zustand';
import { logLevel, type LogLevel } from '../utils/logPresentation';

export type LogSource = 'singbox' | 'sbm';
export type LogLine = { id: number; text: string; level: LogLevel };
type LogBuffer = { lines: LogLine[]; ready: boolean; gap: boolean; discarded: number };

export const emptyBuffer = (): LogBuffer => ({ lines: [], ready: false, gap: false, discarded: 0 });
const cursorKey = (source: LogSource) => `sbm-log-cursor-v1:${source}`;

function readCursor(source: LogSource): string {
  try { return sessionStorage.getItem(cursorKey(source)) || ''; } catch { return ''; }
}

export function createLogSession() {
  const buffers = createStore<Record<LogSource, LogBuffer>>(() => ({ singbox: emptyBuffer(), sbm: emptyBuffer() }));
  const cursors = { singbox: readCursor('singbox'), sbm: readCursor('sbm') };
  let nextID = 0;

  return {
    buffers,
    getCursor: (source: LogSource) => cursors[source],
    saveCursor(source: LogSource, cursor: string) {
      cursors[source] = cursor;
      try { sessionStorage.setItem(cursorKey(source), cursor); } catch { /* 隐私模式下仍支持本次登录续接。 */ }
    },
    makeLine: (text: string): LogLine => ({ id: nextID++, text, level: logLevel(text) }),
  };
}

export const LogSessionContext = createContext<ReturnType<typeof createLogSession> | null>(null);

export function useLogSession() {
  const session = useContext(LogSessionContext);
  if (!session) throw new Error('日志会话未初始化');
  return session;
}
