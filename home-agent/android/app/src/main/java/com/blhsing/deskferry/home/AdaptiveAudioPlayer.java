package com.blhsing.deskferry.home;

import android.media.AudioAttributes;
import android.media.AudioFormat;
import android.media.AudioTrack;
import android.media.MediaCodecList;
import android.media.MediaFormat;
import android.util.Log;

import java.io.IOException;
import java.util.ArrayDeque;

/**
 * Plays adaptive audio (tagged 0x17 records, see "Adaptive audio" in
 * docs/screen-live-protocol.md): an {@link AudioReceiver} decodes each tier's stream with
 * MediaCodec, converts it to 48 kHz stereo and switches tiers without a gap, so the one streaming
 * AudioTrack never changes format. The session thread only queues records; decoding and playback
 * run on this player's thread. A short prefill absorbs network jitter, and the latency gate drops
 * sound rather than letting delay build up.
 */
final class AdaptiveAudioPlayer implements ScreenAudio {
    private static final String LOG_TAG = "DeskFerryScreen";
    /** Hard bound on records waiting for the decoder. */
    private static final int MAX_PENDING_RECORDS = 64;
    private static final long TRACK_BUFFER_MS = 400;
    private static final long IDLE_WAIT_MS = 5;
    private static final int MAX_FAILURES = 5;

    private static final Object PROBE_LOCK = new Object();
    private static Boolean flacAvailable;

    private final Object lock = new Object();
    private final ArrayDeque<byte[]> pending = new ArrayDeque<>();
    private final Thread thread;
    private volatile boolean closed;

    // Player thread only.
    private final AudioLatencyGate gate = new AudioLatencyGate(AacAudioPlayer.MAX_QUEUED_MS, AacAudioPlayer.RESUME_QUEUED_MS);
    private AudioReceiver receiver;
    private AudioTrack track;
    private long framesWritten;
    private boolean playing;
    private int failures;
    private long pendingMs;
    private String lastError = "";

    /** Whether this device has a FLAC decoder, so the Work PC may send lossless audio; probed once. */
    static boolean flacAvailable() {
        synchronized (PROBE_LOCK) {
            if (flacAvailable == null) {
                boolean found = false;
                try {
                    MediaCodecList list = new MediaCodecList(MediaCodecList.REGULAR_CODECS);
                    found = list.findDecoderForFormat(MediaFormat.createAudioFormat(MediaCodecAudioDecoder.FLAC_MIME, 48000, 2)) != null;
                } catch (Throwable error) {
                    Log.w(LOG_TAG, "screen FLAC decoder probe failed: " + error.getMessage());
                }
                flacAvailable = found;
            }
            return flacAvailable;
        }
    }

    AdaptiveAudioPlayer() {
        thread = new Thread(this::run, "DeskFerryScreenAudio");
        thread.setDaemon(true);
        thread.start();
    }

    /** Queues one tagged audio record (0x17 payload). */
    @Override
    public void offer(byte[] data, int offset, int length) {
        if (closed || length < AudioReceiver.RECORD_HEADER) return;
        byte[] record = new byte[length];
        System.arraycopy(data, offset, record, 0, length);
        enqueue(record);
    }

    /**
     * Queues a plain 0x14 record (ADTS AAC from a Work PC that ignores audio_codecs) as stream 0,
     * so one player handles both kinds.
     */
    void offerLegacy(byte[] data, int offset, int length) {
        if (closed || length <= 0) return;
        byte[] record = new byte[AudioReceiver.RECORD_HEADER + length];
        record[0] = (byte) AudioReceiver.TAG_AAC;
        System.arraycopy(data, offset, record, AudioReceiver.RECORD_HEADER, length);
        enqueue(record);
    }

    private void enqueue(byte[] record) {
        synchronized (lock) {
            pending.addLast(record);
            while (pending.size() > MAX_PENDING_RECORDS) pending.removeFirst();
            lock.notifyAll();
        }
    }

    @Override
    public void close() {
        closed = true;
        synchronized (lock) {
            pending.clear();
            lock.notifyAll();
        }
    }

    private byte[] take() throws InterruptedException {
        synchronized (lock) {
            if (pending.isEmpty() && !closed) lock.wait(IDLE_WAIT_MS);
            byte[] record = pending.pollFirst();
            pendingMs = waitingMs();
            return record;
        }
    }

    /** Milliseconds of sound waiting in the queue, from the records' positions. */
    private long waitingMs() {
        long first = -1;
        long last = -1;
        for (byte[] record : pending) {
            long position = 0;
            for (int i = 0; i < 8; i++) position = (position << 8) | (record[3 + i] & 0xFFL);
            if (first < 0 || position < first) first = position;
            if (position > last) last = position;
        }
        return first < 0 ? 0 : AudioLatencyGate.framesToMs(last - first, AudioReceiver.OUTPUT_RATE);
    }

    private void run() {
        receiver = new AudioReceiver(MediaCodecAudioDecoder::open, this::play);
        try {
            while (!closed) {
                try {
                    byte[] record = take();
                    if (record == null || closed) continue;
                    receiver.add(record, 0, record.length);
                    failures = 0;
                } catch (InterruptedException ex) {
                    return;
                } catch (IOException ex) {
                    // A record the decoders cannot take; the stream goes on.
                    String text = ex.getMessage();
                    if (text != null && !text.equals(lastError)) Log.w(LOG_TAG, "screen audio record skipped: " + text);
                    lastError = text == null ? "" : text;
                } catch (Exception ex) {
                    Log.w(LOG_TAG, "screen audio failed: " + ex.getMessage());
                    receiver.close();
                    receiver = new AudioReceiver(MediaCodecAudioDecoder::open, this::play);
                    releaseTrack();
                    if (++failures >= MAX_FAILURES) {
                        Log.w(LOG_TAG, "screen audio stopped after repeated failures");
                        return;
                    }
                }
            }
        } finally {
            receiver.close();
            releaseTrack();
            if (gate.dropped() > 0) Log.i(LOG_TAG, "screen audio dropped " + gate.dropped() + " late pieces");
        }
    }

    private long trackQueuedMs() {
        if (track == null) return 0;
        long queued = framesWritten - (track.getPlaybackHeadPosition() & 0xFFFFFFFFL);
        return AudioLatencyGate.framesToMs(queued, AudioReceiver.OUTPUT_RATE);
    }

    /** The receiver's continuous 48 kHz stereo sound. */
    private void play(short[] samples, int offset, int length) {
        if (closed || length <= 0) return;
        ensureTrack();
        if (!gate.admit(pendingMs + trackQueuedMs())) return;
        if (playing && framesWritten - (track.getPlaybackHeadPosition() & 0xFFFFFFFFL) <= 0) {
            // The track ran dry: pause and prefill again so playback rides out the jitter.
            track.pause();
            playing = false;
        }
        int written = track.write(samples, offset, length - length % 2);
        if (written > 0) framesWritten += written / 2;
        if (!playing && trackQueuedMs() >= AacAudioPlayer.PREFILL_MS) {
            track.play();
            playing = true;
        }
    }

    private void ensureTrack() {
        if (track != null) return;
        int rate = AudioReceiver.OUTPUT_RATE;
        int mask = AudioFormat.CHANNEL_OUT_STEREO;
        int minimum = AudioTrack.getMinBufferSize(rate, mask, AudioFormat.ENCODING_PCM_16BIT);
        int size = (int) Math.max(minimum, rate * 4L * TRACK_BUFFER_MS / 1000);
        AudioTrack created = new AudioTrack.Builder()
                .setAudioAttributes(new AudioAttributes.Builder()
                        .setUsage(AudioAttributes.USAGE_MEDIA)
                        .setContentType(AudioAttributes.CONTENT_TYPE_MOVIE)
                        .build())
                .setAudioFormat(new AudioFormat.Builder()
                        .setSampleRate(rate)
                        .setChannelMask(mask)
                        .setEncoding(AudioFormat.ENCODING_PCM_16BIT)
                        .build())
                .setBufferSizeInBytes(size)
                .setTransferMode(AudioTrack.MODE_STREAM)
                .build();
        if (created.getState() != AudioTrack.STATE_INITIALIZED) {
            created.release();
            throw new IllegalStateException("audio output could not start");
        }
        track = created;
        framesWritten = 0;
        playing = false;
    }

    private void releaseTrack() {
        AudioTrack value = track;
        track = null;
        playing = false;
        if (value == null) return;
        try {
            value.pause();
            value.flush();
        } catch (Exception ignored) {
            // Released below.
        }
        try {
            value.release();
        } catch (Exception ignored) {
            // Nothing more to release.
        }
    }
}
