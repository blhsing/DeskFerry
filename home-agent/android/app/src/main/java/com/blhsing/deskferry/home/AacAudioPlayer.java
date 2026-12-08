package com.blhsing.deskferry.home;

import android.media.AudioAttributes;
import android.media.AudioFormat;
import android.media.AudioTrack;
import android.media.MediaCodec;
import android.media.MediaCodecList;
import android.media.MediaFormat;
import android.util.Log;

import java.nio.ByteBuffer;
import java.util.ArrayDeque;
import java.util.List;

/**
 * Plays the Work PC's sound from live screen audio records (ADTS AAC-LC) with MediaCodec and a
 * streaming AudioTrack. The session thread only queues frames ({@link #offer}); decoding and
 * playback run on this player's own thread. A short prefill absorbs network jitter, and audio is
 * dropped rather than delayed once more than {@link #MAX_QUEUED_MS} is waiting.
 */
final class AacAudioPlayer implements ScreenAudio {
    private static final String LOG_TAG = "DeskFerryScreen";
    static final String MIME = "audio/mp4a-latm";
    /** Drop audio above this much queued (frames waiting plus PCM in the track). */
    static final long MAX_QUEUED_MS = 250;
    /** Once dropping, resume when the queue has drained to this. */
    static final long RESUME_QUEUED_MS = 120;
    /** PCM queued before playback starts, and again after the track ran dry. */
    static final long PREFILL_MS = 60;
    /** Hard bound on compressed frames waiting for the decoder (about 340 ms at 48 kHz). */
    private static final int MAX_PENDING_FRAMES = 16;
    private static final long TRACK_BUFFER_MS = 400;
    private static final long CODEC_TIMEOUT_US = 10_000;
    private static final long IDLE_WAIT_MS = 5;
    private static final int MAX_FAILURES = 5;

    private static final Object PROBE_LOCK = new Object();
    private static Boolean available;

    private final Object lock = new Object();
    private final ArrayDeque<byte[]> pending = new ArrayDeque<>();
    private final Thread thread;
    private volatile boolean closed;

    // Player thread only.
    private final MediaCodec.BufferInfo info = new MediaCodec.BufferInfo();
    private final AudioLatencyGate gate = new AudioLatencyGate(MAX_QUEUED_MS, RESUME_QUEUED_MS);
    private MediaCodec codec;
    private int codecRate;
    private int codecChannels;
    private long pts;
    private AudioTrack track;
    private int trackRate;
    private int trackChannels;
    private int framesWritten;
    private boolean playing;
    private byte[] pcm = new byte[0];
    private int failures;
    private int pendingSamples;

    /** Whether the device has an AAC decoder; probed once. */
    static boolean available() {
        synchronized (PROBE_LOCK) {
            if (available == null) {
                boolean found = false;
                try {
                    MediaCodecList list = new MediaCodecList(MediaCodecList.REGULAR_CODECS);
                    found = list.findDecoderForFormat(MediaFormat.createAudioFormat(MIME, 48000, 2)) != null;
                } catch (Throwable error) {
                    Log.w(LOG_TAG, "screen audio decoder probe failed: " + error.getMessage());
                }
                available = found;
            }
            return available;
        }
    }

    AacAudioPlayer() {
        thread = new Thread(this::run, "DeskFerryScreenAudio");
        thread.setDaemon(true);
        thread.start();
    }

    /** Queues the ADTS frames of one audio record. Any thread; never blocks for long. */
    @Override
    public void offer(byte[] data, int offset, int length) {
        if (closed) return;
        List<byte[]> frames = AdtsFrames.split(data, offset, length);
        if (frames.isEmpty()) return;
        synchronized (lock) {
            for (byte[] frame : frames) pending.addLast(frame);
            while (pending.size() > MAX_PENDING_FRAMES) pending.removeFirst();
            lock.notifyAll();
        }
    }

    /** Stops playback; the player thread releases the codec and track. Any thread. */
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
            byte[] frame = pending.pollFirst();
            pendingSamples = 0;
            for (byte[] waiting : pending) {
                AdtsFrames.Header header = AdtsFrames.parse(waiting, 0, waiting.length);
                if (header != null) pendingSamples += header.samples;
            }
            return frame;
        }
    }

    private void run() {
        try {
            while (!closed) {
                try {
                    if (codec != null) drainOutput(0);
                    byte[] frame = take();
                    if (frame == null || closed) continue;
                    AdtsFrames.Header header = AdtsFrames.parse(frame, 0, frame.length);
                    if (header == null || header.channels > 2) continue;
                    if (!gate.admit(queuedMs(header))) continue;
                    if (codec == null || header.sampleRate != codecRate || header.channels != codecChannels) {
                        openCodec(header);
                    }
                    feed(frame, header);
                    failures = 0;
                } catch (InterruptedException ex) {
                    return;
                } catch (Exception ex) {
                    Log.w(LOG_TAG, "screen audio failed: " + ex.getMessage());
                    releaseCodec();
                    releaseTrack();
                    if (++failures >= MAX_FAILURES) {
                        Log.w(LOG_TAG, "screen audio stopped after repeated failures");
                        return;
                    }
                }
            }
        } finally {
            releaseCodec();
            releaseTrack();
            if (gate.dropped() > 0) Log.i(LOG_TAG, "screen audio dropped " + gate.dropped() + " late frames");
        }
    }

    /** Milliseconds queued ahead of a new frame: waiting frames plus PCM not yet played. */
    private long queuedMs(AdtsFrames.Header header) {
        long waiting = AudioLatencyGate.framesToMs(pendingSamples, header.sampleRate);
        return waiting + trackQueuedMs();
    }

    private long trackQueuedMs() {
        if (track == null) return 0;
        int queued = framesWritten - track.getPlaybackHeadPosition();
        return AudioLatencyGate.framesToMs(queued, trackRate);
    }

    private void openCodec(AdtsFrames.Header header) throws Exception {
        releaseCodec();
        MediaFormat format = MediaFormat.createAudioFormat(MIME, header.sampleRate, header.channels);
        format.setInteger(MediaFormat.KEY_IS_ADTS, 1);
        MediaCodec created = MediaCodec.createDecoderByType(MIME);
        try {
            created.configure(format, null, null, 0);
            created.start();
        } catch (Exception ex) {
            created.release();
            throw ex;
        }
        codec = created;
        codecRate = header.sampleRate;
        codecChannels = header.channels;
        pts = 0;
    }

    private void feed(byte[] frame, AdtsFrames.Header header) {
        int index = codec.dequeueInputBuffer(CODEC_TIMEOUT_US);
        if (index < 0) {
            drainOutput(0);
            index = codec.dequeueInputBuffer(CODEC_TIMEOUT_US);
            if (index < 0) return; // The decoder is behind; drop this frame.
        }
        ByteBuffer input = codec.getInputBuffer(index);
        if (input == null || input.capacity() < frame.length) {
            codec.queueInputBuffer(index, 0, 0, pts, 0);
            return;
        }
        input.clear();
        input.put(frame);
        codec.queueInputBuffer(index, 0, frame.length, pts, 0);
        pts += header.durationUs();
        drainOutput(2_000);
    }

    private void drainOutput(long timeoutUs) {
        while (!closed) {
            int index = codec.dequeueOutputBuffer(info, timeoutUs);
            timeoutUs = 0;
            if (index == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) {
                MediaFormat format = codec.getOutputFormat();
                ensureTrack(format.getInteger(MediaFormat.KEY_SAMPLE_RATE), format.getInteger(MediaFormat.KEY_CHANNEL_COUNT));
                continue;
            }
            if (index == MediaCodec.INFO_TRY_AGAIN_LATER) return;
            if (index < 0) continue;
            try {
                ByteBuffer output = codec.getOutputBuffer(index);
                if (output != null && info.size > 0) {
                    if (pcm.length < info.size) pcm = new byte[info.size];
                    output.position(info.offset);
                    output.limit(info.offset + info.size);
                    output.get(pcm, 0, info.size);
                    write(pcm, info.size);
                }
            } finally {
                codec.releaseOutputBuffer(index, false);
            }
        }
    }

    private void ensureTrack(int rate, int channels) {
        if (track != null && rate == trackRate && channels == trackChannels) return;
        releaseTrack();
        if (channels != 1 && channels != 2) throw new IllegalStateException("unsupported audio channel count " + channels);
        int mask = channels == 1 ? AudioFormat.CHANNEL_OUT_MONO : AudioFormat.CHANNEL_OUT_STEREO;
        int minimum = AudioTrack.getMinBufferSize(rate, mask, AudioFormat.ENCODING_PCM_16BIT);
        int size = (int) Math.max(minimum, rate * channels * 2L * TRACK_BUFFER_MS / 1000);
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
        trackRate = rate;
        trackChannels = channels;
        framesWritten = 0;
        playing = false;
    }

    private void write(byte[] data, int size) {
        if (track == null) ensureTrack(codecRate, codecChannels);
        int frameBytes = 2 * trackChannels;
        if (playing && framesWritten - track.getPlaybackHeadPosition() <= 0) {
            // The track ran dry: pause and prefill again so playback rides out the jitter.
            track.pause();
            playing = false;
        }
        int written = track.write(data, 0, size - size % frameBytes);
        if (written > 0) framesWritten += written / frameBytes;
        if (!playing && trackQueuedMs() >= PREFILL_MS) {
            track.play();
            playing = true;
        }
    }

    private void releaseCodec() {
        MediaCodec value = codec;
        codec = null;
        if (value == null) return;
        try {
            value.stop();
        } catch (Exception ignored) {
        }
        try {
            value.release();
        } catch (Exception ignored) {
        }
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
        }
        try {
            value.release();
        } catch (Exception ignored) {
        }
    }
}
