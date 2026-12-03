import { useEffect, useRef } from 'react';

import API from '../api';

export const TRACK_VIEW_DWELL_MS = 3000;

export default function useTrackView(packageId?: string, version?: string, dwellMs: number = TRACK_VIEW_DWELL_MS) {
  const viewKey = packageId && version ? `${packageId}@${version}` : null;
  const activeKeyRef = useRef<string | null>(null);
  const trackedKeyRef = useRef<string | null>(null);

  activeKeyRef.current = viewKey;

  useEffect(() => {
    if (!packageId || !version || !viewKey) {
      return;
    }

    if (typeof navigator !== 'undefined' && navigator.webdriver === true) {
      return;
    }

    if (trackedKeyRef.current === viewKey) {
      return;
    }

    let timer: ReturnType<typeof setTimeout> | null = null;

    const clearTimer = () => {
      if (timer !== null) {
        clearTimeout(timer);
        timer = null;
      }
    };

    const startTimer = () => {
      clearTimer();
      if (document.visibilityState !== 'visible' || trackedKeyRef.current === viewKey) {
        return;
      }
      timer = setTimeout(() => {
        timer = null;
        if (
          document.visibilityState !== 'visible' ||
          activeKeyRef.current !== viewKey ||
          trackedKeyRef.current === viewKey
        ) {
          return;
        }
        if (typeof navigator !== 'undefined' && navigator.webdriver === true) {
          return;
        }
        trackedKeyRef.current = viewKey;
        void Promise.resolve(API.trackView(packageId, version)).catch(() => {
          // Do not surface telemetry errors to users
        });
      }, dwellMs);
    };

    const handleVisibilityChange = () => {
      if (document.visibilityState === 'visible') {
        startTimer();
      } else {
        clearTimer();
      }
    };

    const handlePageHide = () => {
      clearTimer();
    };

    document.addEventListener('visibilitychange', handleVisibilityChange);
    window.addEventListener('pagehide', handlePageHide);

    if (document.visibilityState === 'visible') {
      startTimer();
    }

    return () => {
      clearTimer();
      document.removeEventListener('visibilitychange', handleVisibilityChange);
      window.removeEventListener('pagehide', handlePageHide);
    };
  }, [packageId, version, viewKey, dwellMs]);
}
