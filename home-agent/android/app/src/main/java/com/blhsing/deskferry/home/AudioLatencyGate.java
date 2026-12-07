package com.blhsing.deskferry.home;

/**
 * Keeps live audio near real time: once more than {@code maxMs} is queued it drops audio until
 * the queue has drained to {@code resumeMs}, instead of letting delay build up. Not thread safe.
 */
final class AudioLatencyGate {
    private final long maxMs;
    private final long resumeMs;
    private boolean dropping;
    private long dropped;

    AudioLatencyGate(long maxMs, long resumeMs) {
        if (resumeMs > maxMs) throw new IllegalArgumentException("resume above maximum");
        this.maxMs = maxMs;
        this.resumeMs = resumeMs;
    }

    /** Whether the next piece of audio should be played with {@code queuedMs} already queued. */
    boolean admit(long queuedMs) {
        if (dropping) {
            if (queuedMs > resumeMs) {
                dropped++;
                return false;
            }
            dropping = false;
            return true;
        }
        if (queuedMs > maxMs) {
            dropping = true;
            dropped++;
            return false;
        }
        return true;
    }

    boolean dropping() {
        return dropping;
    }

    long dropped() {
        return dropped;
    }

    /** Milliseconds of {@code frames} PCM frames at {@code rate} Hz. */
    static long framesToMs(long frames, int rate) {
        return rate <= 0 || frames <= 0 ? 0 : frames * 1000 / rate;
    }
}
