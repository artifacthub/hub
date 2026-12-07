import { act, render } from '@testing-library/react';
import { StrictMode } from 'react';
import { vi } from 'vitest';

import API from '../api';
import useTrackView, { TRACK_VIEW_DWELL_MS } from './useTrackView';

vi.mock('../api');

interface HarnessProps {
  packageId?: string;
  version?: string;
  extraProp?: string;
}

const Harness = ({ packageId, version }: HarnessProps) => {
  useTrackView(packageId, version);
  return null;
};

function setVisibilityState(state: DocumentVisibilityState) {
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    value: state,
  });
}

function setWebdriver(value: boolean | undefined) {
  Object.defineProperty(navigator, 'webdriver', {
    configurable: true,
    value,
  });
}

describe('useTrackView', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    setVisibilityState('visible');
    setWebdriver(false);
    vi.mocked(API).trackView.mockResolvedValue(null);
  });

  afterEach(() => {
    vi.clearAllMocks();
    vi.useRealTimers();
    setVisibilityState('visible');
    setWebdriver(false);
  });

  it('does not send before 3s and sends once after 3s continuous visible dwell', () => {
    render(<Harness packageId="pkg-1" version="1.0.0" />);

    act(() => {
      vi.advanceTimersByTime(TRACK_VIEW_DWELL_MS - 1);
    });
    expect(API.trackView).not.toHaveBeenCalled();

    act(() => {
      vi.advanceTimersByTime(1);
    });
    expect(API.trackView).toHaveBeenCalledTimes(1);
    expect(API.trackView).toHaveBeenCalledWith('pkg-1', '1.0.0');

    // Advancing further does not send again
    act(() => {
      vi.advanceTimersByTime(10000);
    });
    expect(API.trackView).toHaveBeenCalledTimes(1);
  });

  it('pauses and resets dwell when hidden before 3s, then restarts when visible again', () => {
    render(<Harness packageId="pkg-1" version="1.0.0" />);

    act(() => {
      vi.advanceTimersByTime(2000);
    });
    expect(API.trackView).not.toHaveBeenCalled();

    // Hide tab before dwell completes
    act(() => {
      setVisibilityState('hidden');
      document.dispatchEvent(new Event('visibilitychange'));
      vi.advanceTimersByTime(5000);
    });
    expect(API.trackView).not.toHaveBeenCalled();

    // Return to tab -> must dwell a full 3s continuously
    act(() => {
      setVisibilityState('visible');
      document.dispatchEvent(new Event('visibilitychange'));
      vi.advanceTimersByTime(2999);
    });
    expect(API.trackView).not.toHaveBeenCalled();

    act(() => {
      vi.advanceTimersByTime(1);
    });
    expect(API.trackView).toHaveBeenCalledTimes(1);
    expect(API.trackView).toHaveBeenCalledWith('pkg-1', '1.0.0');
  });

  it('does not send when mounted hidden until page becomes visible for 3s', () => {
    setVisibilityState('hidden');
    render(<Harness packageId="pkg-1" version="1.0.0" />);

    act(() => {
      vi.advanceTimersByTime(10000);
    });
    expect(API.trackView).not.toHaveBeenCalled();

    act(() => {
      setVisibilityState('visible');
      document.dispatchEvent(new Event('visibilitychange'));
      vi.advanceTimersByTime(TRACK_VIEW_DWELL_MS);
    });
    expect(API.trackView).toHaveBeenCalledTimes(1);
  });

  it('skips tracking when navigator.webdriver is true', () => {
    setWebdriver(true);
    render(<Harness packageId="pkg-1" version="1.0.0" />);

    act(() => {
      vi.advanceTimersByTime(TRACK_VIEW_DWELL_MS * 2);
    });
    expect(API.trackView).not.toHaveBeenCalled();
  });

  it('cancels pending timer on unmount and on pagehide', () => {
    const { unmount } = render(<Harness packageId="pkg-1" version="1.0.0" />);

    act(() => {
      vi.advanceTimersByTime(2000);
    });
    unmount();
    act(() => {
      vi.advanceTimersByTime(TRACK_VIEW_DWELL_MS);
    });
    expect(API.trackView).not.toHaveBeenCalled();

    render(<Harness packageId="pkg-2" version="1.0.0" />);
    act(() => {
      vi.advanceTimersByTime(2000);
      window.dispatchEvent(new Event('pagehide'));
      vi.advanceTimersByTime(TRACK_VIEW_DWELL_MS);
    });
    expect(API.trackView).not.toHaveBeenCalled();
  });

  it('cancels timer on version switch and tracks only the active version', () => {
    const { rerender } = render(<Harness packageId="pkg-1" version="1.0.0" />);

    act(() => {
      vi.advanceTimersByTime(2000);
    });
    rerender(<Harness packageId="pkg-1" version="2.0.0" />);

    act(() => {
      vi.advanceTimersByTime(2000);
    });
    expect(API.trackView).not.toHaveBeenCalled();

    act(() => {
      vi.advanceTimersByTime(1000);
    });
    expect(API.trackView).toHaveBeenCalledTimes(1);
    expect(API.trackView).toHaveBeenCalledWith('pkg-1', '2.0.0');
  });

  it('sends only once under React StrictMode double-effect and equivalent rerenders', () => {
    const { rerender } = render(
      <StrictMode>
        <Harness packageId="pkg-1" version="1.0.0" extraProp="a" />
      </StrictMode>
    );

    act(() => {
      vi.advanceTimersByTime(TRACK_VIEW_DWELL_MS);
    });
    expect(API.trackView).toHaveBeenCalledTimes(1);

    rerender(
      <StrictMode>
        <Harness packageId="pkg-1" version="1.0.0" extraProp="b" />
      </StrictMode>
    );
    act(() => {
      vi.advanceTimersByTime(TRACK_VIEW_DWELL_MS);
    });
    expect(API.trackView).toHaveBeenCalledTimes(1);
  });

  it('swallows API.trackView failures silently', async () => {
    vi.mocked(API).trackView.mockRejectedValue(new Error('network error'));
    render(<Harness packageId="pkg-1" version="1.0.0" />);

    await act(async () => {
      vi.advanceTimersByTime(TRACK_VIEW_DWELL_MS);
      await Promise.resolve();
    });
    expect(API.trackView).toHaveBeenCalledTimes(1);
  });
});
