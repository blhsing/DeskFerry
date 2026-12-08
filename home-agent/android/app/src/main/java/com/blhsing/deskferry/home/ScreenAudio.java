package com.blhsing.deskferry.home;

/** Plays the Work PC's sound from a live screen session's audio records. */
interface ScreenAudio {
    /** Queues one record's payload (without its record-type byte). Any thread; never blocks for long. */
    void offer(byte[] data, int offset, int length);

    /** Stops playback and releases the decoder and output. Any thread. */
    void close();
}
