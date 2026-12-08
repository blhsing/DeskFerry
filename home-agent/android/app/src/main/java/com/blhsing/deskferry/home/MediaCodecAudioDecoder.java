package com.blhsing.deskferry.home;

import android.media.AudioFormat;
import android.media.MediaCodec;
import android.media.MediaFormat;
import android.os.Build;

import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.util.Arrays;

/**
 * Decodes one adaptive audio stream with MediaCodec: AAC-LC configured from the first ADTS
 * header's rate and channels, or FLAC configured with the stream's config record ("fLaC" and
 * STREAMINFO) as {@code csd-0}. Decoding is synchronous on the caller's thread: each record is
 * fed and whatever PCM the codec has ready is returned (codecs lag a few frames behind, which the
 * receiver's alignment absorbs).
 */
final class MediaCodecAudioDecoder implements AudioReceiver.StreamDecoder {
    static final String AAC_MIME = "audio/mp4a-latm";
    static final String FLAC_MIME = "audio/flac";
    private static final long CODEC_TIMEOUT_US = 10_000;

    private final MediaCodec codec;
    private final MediaCodec.BufferInfo info = new MediaCodec.BufferInfo();
    private int rate;
    private int channels;
    private boolean floatOutput;
    private short[] collected = new short[4096];
    private int collectedLength;
    /** The presentation time of the first output collected by this decode, or -1. */
    private long collectedPts;

    /** Opens a decoder for a stream from its first record. */
    static AudioReceiver.StreamDecoder open(int tag, byte[] data, int offset, int length) throws IOException {
        MediaFormat format;
        String mime;
        if (tag == AudioReceiver.TAG_AAC) {
            AdtsFrames.Header header = AdtsFrames.parse(data, offset, length);
            if (header == null || header.channels < 1 || header.channels > 2) throw new IOException("invalid AAC audio record");
            mime = AAC_MIME;
            format = MediaFormat.createAudioFormat(mime, header.sampleRate, header.channels);
            format.setInteger(MediaFormat.KEY_IS_ADTS, 1);
        } else if (tag == AudioReceiver.TAG_FLAC_CONFIG) {
            AudioReceiver.FlacInfo flac = AudioReceiver.FlacInfo.parse(data, offset, length);
            mime = FLAC_MIME;
            format = MediaFormat.createAudioFormat(mime, flac.rate, flac.channels);
            format.setByteBuffer("csd-0", ByteBuffer.wrap(Arrays.copyOfRange(data, offset, offset + length)));
            if (Build.VERSION.SDK_INT >= 24) format.setInteger(MediaFormat.KEY_PCM_ENCODING, AudioFormat.ENCODING_PCM_16BIT);
        } else {
            throw new IOException("audio stream starts without its config (tag " + tag + ")");
        }
        MediaCodec created = null;
        try {
            created = MediaCodec.createDecoderByType(mime);
            created.configure(format, null, null, 0);
            created.start();
        } catch (Exception ex) {
            if (created != null) created.release();
            throw new IOException("cannot start the " + mime + " decoder: " + ex.getMessage(), ex);
        }
        return new MediaCodecAudioDecoder(created, format.getInteger(MediaFormat.KEY_SAMPLE_RATE),
                format.getInteger(MediaFormat.KEY_CHANNEL_COUNT));
    }

    private MediaCodecAudioDecoder(MediaCodec codec, int rate, int channels) {
        this.codec = codec;
        this.rate = rate;
        this.channels = channels;
    }

    @Override
    public AudioReceiver.Decoded decode(int tag, byte[] data, int offset, int length, long stamp) throws IOException {
        collectedLength = 0;
        collectedPts = -1;
        try {
            if (tag == AudioReceiver.TAG_AAC) {
                // Each ADTS frame decodes to 1024 samples at its rate: stamp them one after
                // another in 48 kHz frames, carried through MediaCodec as presentation times.
                long frames48 = 0;
                for (byte[] frame : AdtsFrames.split(data, offset, length)) {
                    AdtsFrames.Header header = AdtsFrames.parse(frame, 0, frame.length);
                    feed(frame, 0, frame.length, toUs(stamp + frames48));
                    frames48 += header == null ? 1024 : 1024L * AudioReceiver.OUTPUT_RATE / header.sampleRate;
                }
            } else if (tag == AudioReceiver.TAG_FLAC) {
                feed(data, offset, length, toUs(stamp));
            } // TAG_FLAC_CONFIG configured the codec already.
            drain(0);
        } catch (IllegalStateException ex) {
            throw new IOException("audio decoder failed: " + ex.getMessage(), ex);
        }
        if (collectedLength == 0) return AudioReceiver.Decoded.EMPTY;
        long first = collectedPts < 0 ? AudioReceiver.NO_STAMP : Math.round(collectedPts * (double) AudioReceiver.OUTPUT_RATE / 1e6);
        return new AudioReceiver.Decoded(Arrays.copyOf(collected, collectedLength), rate, channels, first);
    }

    /** A stamp (48 kHz frames; never negative in practice) as microseconds. */
    private static long toUs(long frames48) {
        return Math.max(0, Math.round(frames48 * 1e6 / AudioReceiver.OUTPUT_RATE));
    }

    private void feed(byte[] data, int offset, int length, long pts) {
        int index = codec.dequeueInputBuffer(CODEC_TIMEOUT_US);
        if (index < 0) {
            drain(0);
            index = codec.dequeueInputBuffer(CODEC_TIMEOUT_US);
            if (index < 0) return; // the decoder is behind; drop this frame
        }
        ByteBuffer input = codec.getInputBuffer(index);
        if (input == null || input.capacity() < length) {
            codec.queueInputBuffer(index, 0, 0, pts, 0);
            return;
        }
        input.clear();
        input.put(data, offset, length);
        codec.queueInputBuffer(index, 0, length, pts, 0);
        drain(2_000);
    }

    private void drain(long timeoutUs) {
        while (true) {
            int index = codec.dequeueOutputBuffer(info, timeoutUs);
            timeoutUs = 0;
            if (index == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) {
                MediaFormat format = codec.getOutputFormat();
                rate = format.getInteger(MediaFormat.KEY_SAMPLE_RATE);
                channels = format.getInteger(MediaFormat.KEY_CHANNEL_COUNT);
                floatOutput = Build.VERSION.SDK_INT >= 24 && format.containsKey(MediaFormat.KEY_PCM_ENCODING)
                        && format.getInteger(MediaFormat.KEY_PCM_ENCODING) == AudioFormat.ENCODING_PCM_FLOAT;
                continue;
            }
            if (index == MediaCodec.INFO_TRY_AGAIN_LATER) return;
            if (index < 0) continue;
            try {
                ByteBuffer output = codec.getOutputBuffer(index);
                if (output != null && info.size > 0) {
                    if (collectedPts < 0) collectedPts = info.presentationTimeUs;
                    output.position(info.offset);
                    output.limit(info.offset + info.size);
                    output.order(ByteOrder.LITTLE_ENDIAN);
                    if (floatOutput) {
                        int count = info.size / 4;
                        ensure(count);
                        for (int i = 0; i < count; i++) {
                            float value = output.getFloat();
                            collected[collectedLength++] = (short) Math.max(-32768, Math.min(32767, Math.round(value * 32767f)));
                        }
                    } else {
                        int count = info.size / 2;
                        ensure(count);
                        output.asShortBuffer().get(collected, collectedLength, count);
                        collectedLength += count;
                    }
                }
            } finally {
                codec.releaseOutputBuffer(index, false);
            }
        }
    }

    private void ensure(int more) {
        if (collectedLength + more > collected.length) {
            collected = Arrays.copyOf(collected, Math.max(collectedLength + more, collected.length * 2));
        }
    }

    @Override
    public void close() {
        try {
            codec.stop();
        } catch (Exception ignored) {
            // Released below.
        }
        try {
            codec.release();
        } catch (Exception ignored) {
            // Nothing more to release.
        }
    }
}
