import { useLayoutEffect, useRef } from 'react';
import { useDesktopMode } from '../store/desktopMode';

type CloseStatus = 'clean' | 'dirty' | 'saving';

function useCloseCheck(check: () => CloseStatus, active: boolean, browser = false) {
  const desktop = useDesktopMode();
  const latest = useRef(check);
  useLayoutEffect(() => { latest.current = check; });
  useLayoutEffect(() => {
    if (!active || (!desktop && !browser)) return;
    const warn = (event: BeforeUnloadEvent) => {
      if (latest.current() === 'clean') return;
      event.preventDefault();
      event.returnValue = '';
    };
    const saving = (event: Event) => {
      if (latest.current() === 'saving') event.preventDefault();
    };
    window.addEventListener('beforeunload', warn);
    if (desktop) window.addEventListener('sbm:panel-saving', saving);
    return () => {
      window.removeEventListener('beforeunload', warn);
      window.removeEventListener('sbm:panel-saving', saving);
    };
  }, [active, browser, desktop]);
}

export default function useUnsavedChanges(dirty: boolean, saving = false, browser = false) {
  useCloseCheck(() => saving ? 'saving' : dirty ? 'dirty' : 'clean', dirty || saving, browser);
}

// Modal editors initialize their draft before opening; retain that snapshot
// until close. Compare only on a close/navigation attempt, not on each edit.
export function useDraftCloseGuard(open: boolean, value: unknown, saving = false) {
  const baseline = useRef<unknown>(null);
  useLayoutEffect(() => {
    if (!open) baseline.current = null;
    else if (baseline.current === null) baseline.current = value;
  }, [open, value]);
  useCloseCheck(() => {
    if (saving) return 'saving';
    return JSON.stringify(value) !== JSON.stringify(baseline.current) ? 'dirty' : 'clean';
  }, open);
}
