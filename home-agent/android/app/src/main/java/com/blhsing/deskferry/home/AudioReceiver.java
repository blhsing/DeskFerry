package com.blhsing.deskferry.home;

import java.io.IOException;
import java.util.Arrays;

/**
 * Turns tagged audio records (0x17, see "Adaptive audio" in docs/screen-live-protocol.md) into a
 * continuous 48 kHz stereo stream. It decodes each stream and, when the Work PC switches tiers,
 * crossfades from the old stream into the new one at the same moment of the Work PC's sound, by
 * the records' stamps (which MediaCodec carries through as presentation times), so the switch
 * cannot be heard. A port of {@code AudioReceiver} in internal/screenview/live_audio_tiers.go; kept free
 * of Android APIs (decoders come from a factory) so it can be unit tested on the JVM. Not thread
 * safe: the audio player's thread owns it.
 */
final class AudioReceiver {
    static final int OUTPUT_RATE = 48000;
    static final int OUTPUT_CHANNELS = 2;
    /** Size of a tagged audio record's header: tag, stream (2), position (8). */
    static final int RECORD_HEADER = 11;
    /** ADTS AAC-LC frames (rate and channels in each header). */
    static final int TAG_AAC = 1;
    /** "fLaC" and a STREAMINFO block; the stream's FLAC frames follow. */
    static final int TAG_FLAC_CONFIG = 3;
    /** One FLAC frame. */
    static final int TAG_FLAC = 4;

    // Streams reach the viewer up to about 80 ms apart (a codec's own delay plus the frames
    // encoders and decoders wait for); see the Go reference for the measurements.

    /**
     * Decoded audio kept back (frames, 90 ms) so a switch can crossfade from it even into a new
     * stream that is behind.
     */
    static final int HOLD = 4320;
    /** Crossfade length (frames, 20 ms). */
    static final int FADE = 960;
    /** A new stream's first frames that may hold its codec's priming. */
    static final int WARMUP = 2048;
    /** A stamp this far past a stream's decoded end means records were lost. */
    static final int RESYNC = 4096;
    /** New-stream frames after the old one stopped before switching without the exact moment. */
    static final int STALLED = 9600;
    /** A Decoded whose decoder did not say which moment it holds. */
    static final long NO_STAMP = Long.MIN_VALUE;

    /** One decoded piece of a stream. */
    static final class Decoded {
        static final Decoded EMPTY = new Decoded(new short[0], OUTPUT_RATE, OUTPUT_CHANNELS);
        /** 16-bit interleaved PCM. */
        final short[] pcm;
        final int rate;
        final int channels;
        /** The Work PC's 48 kHz frame of the first sample, or NO_STAMP. */
        final long stamp;

        Decoded(short[] pcm, int rate, int channels) {
            this(pcm, rate, channels, NO_STAMP);
        }

        Decoded(short[] pcm, int rate, int channels, long stamp) {
            this.pcm = pcm;
            this.rate = rate;
            this.channels = channels;
            this.stamp = stamp;
        }
    }

    /** Decodes one stream's records. */
    interface StreamDecoder {
        /** Decodes one record whose sound starts at the Work PC's 48 kHz frame {@code stamp}. */
        Decoded decode(int tag, byte[] data, int offset, int length, long stamp) throws IOException;

        void close();
    }

    /** Opens a decoder for a stream from its first record. */
    interface DecoderFactory {
        StreamDecoder open(int tag, byte[] data, int offset, int length) throws IOException;
    }

    /** Receives the continuous 48 kHz stereo sound. */
    interface Output {
        void play(short[] samples, int offset, int length);
    }

    /** A parsed tagged audio record; the data stays in the record's array. */
    static final class Record {
        final int tag;
        final int stream;
        final long position;
        final byte[] array;
        final int dataOffset;
        final int dataLength;

        Record(int tag, int stream, long position, byte[] array, int dataOffset, int dataLength) {
            this.tag = tag;
            this.stream = stream;
            this.position = position;
            this.array = array;
            this.dataOffset = dataOffset;
            this.dataLength = dataLength;
        }
    }

    /** Splits a tagged audio record (without its record-type byte). */
    static Record parse(byte[] record, int offset, int length) throws IOException {
        if (length < RECORD_HEADER) throw new IOException("short audio record");
        int stream = ((record[offset + 1] & 0xFF) << 8) | (record[offset + 2] & 0xFF);
        long position = 0;
        for (int i = 0; i < 8; i++) position = (position << 8) | (record[offset + 3 + i] & 0xFFL);
        return new Record(record[offset] & 0xFF, stream, position, record, offset + RECORD_HEADER, length - RECORD_HEADER);
    }

    /** A growable run of interleaved stereo samples. */
    static final class Samples {
        short[] data = new short[0];
        int length;

        void append(short[] source, int offset, int count) {
            if (length + count > data.length) data = Arrays.copyOf(data, Math.max(length + count, data.length * 2 + 64));
            System.arraycopy(source, offset, data, length, count);
            length += count;
        }

        /** Drops the first {@code count} samples. */
        void dropFront(int count) {
            count = Math.min(count, length);
            System.arraycopy(data, count, data, 0, length - count);
            length -= count;
        }

        int frames() {
            return length / 2;
        }
    }

    private static final class Stream {
        final int id;
        final StreamDecoder decoder;
        /** 48 kHz stereo, not yet played. */
        final Samples pcm = new Samples();
        /** The stamp of the stream's first record, and of pcm's first frame. */
        final long first;
        long start;
        boolean started;

        Stream(int id, StreamDecoder decoder, long first) {
            this.id = id;
            this.decoder = decoder;
            this.first = first;
            this.start = first;
        }

        long end() {
            return start + pcm.frames();
        }
    }

    /** Hears each switch: the moment it crossfaded at, and whether it had to skip ahead. */
    interface SwitchListener {
        void switched(long at, long oldStart, long freshStart, long freshFirst, long freshEnd, int fade, boolean stalled);
    }

    private final DecoderFactory factory;
    private final Output output;
    private Stream current;
    private Stream next;
    /** How much of the new stream had arrived when the old one last delivered sound. */
    private int freshWhenOldGrew;
    SwitchListener switchListener;

    AudioReceiver(DecoderFactory factory, Output output) {
        this.factory = factory;
        this.output = output;
    }

    /** Releases the decoders. */
    void close() {
        if (current != null) current.decoder.close();
        if (next != null) next.decoder.close();
        current = null;
        next = null;
    }

    /** The stream now playing, or -1. */
    int currentStream() {
        return current == null ? -1 : current.id;
    }

    /** Takes one tagged audio record (without its record-type byte). */
    void add(byte[] record, int offset, int length) throws IOException {
        Record parsed = parse(record, offset, length);
        int id = parsed.stream;
        Stream stream;
        if (current != null && id == current.id) {
            stream = current;
        } else if (next != null && id == next.id) {
            stream = next;
        } else if (current != null && streamBefore(id, current.id)) {
            return; // an old stream's last records
        } else {
            StreamDecoder decoder = factory.open(parsed.tag, parsed.array, parsed.dataOffset, parsed.dataLength);
            stream = new Stream(id, decoder, parsed.position);
            if (current == null) {
                current = stream;
            } else {
                if (next != null) next.decoder.close();
                next = stream;
                freshWhenOldGrew = 0;
            }
        }
        Decoded decoded = stream.decoder.decode(parsed.tag, parsed.array, parsed.dataOffset, parsed.dataLength, parsed.position);
        if (decoded != null && decoded.pcm.length > 0) {
            short[] pcm = resample(decoded.pcm, decoded.rate, decoded.channels, OUTPUT_RATE, OUTPUT_CHANNELS);
            if (!stream.started) {
                stream.started = true;
                if (decoded.stamp != NO_STAMP) stream.start = decoded.stamp;
            } else if (decoded.stamp != NO_STAMP && decoded.stamp - stream.end() > RESYNC) {
                // Records were lost: keep the sound at its stamps with silence.
                long gap = decoded.stamp - stream.end();
                if (gap > OUTPUT_RATE) {
                    stream.pcm.dropFront(stream.pcm.length);
                    stream.start = decoded.stamp;
                } else {
                    stream.pcm.append(new short[(int) (2 * gap)], 0, (int) (2 * gap));
                }
            }
            stream.pcm.append(pcm, 0, pcm.length);
            if (stream == current && next != null) freshWhenOldGrew = next.pcm.frames();
        }
        if (next != null) trySwitch();
        flush();
    }

    /** Whether stream a precedes b (ids wrap around at 16 bits). */
    static boolean streamBefore(int a, int b) {
        return (short) (a - b) < 0;
    }

    /** Plays the current stream, always keeping HOLD frames back. */
    private void flush() {
        if (current == null) return;
        int hold = HOLD * 2;
        if (current.pcm.length <= hold) return;
        int out = current.pcm.length - hold;
        output.play(current.pcm.data, 0, out);
        current.start += out / 2;
        current.pcm.dropFront(out);
    }

    /**
     * Crossfades into the new stream at the stamp of the first sound held back, once the new
     * stream has decoded that moment (past its codec's warm-up) and the crossfade after it.
     */
    private void trySwitch() {
        Stream old = current;
        Stream fresh = next;
        if (!fresh.started) return;
        long at = old.start;
        int fade = Math.min(FADE, old.pcm.frames());
        long ready = Math.max(fresh.first + WARMUP, fresh.start);
        boolean stalled = fresh.pcm.frames() - freshWhenOldGrew >= STALLED;
        if (!(at >= ready && at + fade <= fresh.end())) {
            if (!stalled || ready + fade > fresh.end()) return;
            // The old stream stopped before the new one reached the moment: continue the new one
            // from where it is ready.
            at = Math.min(Math.max(at, ready), fresh.end() - fade);
        }
        if (switchListener != null) {
            switchListener.switched(at, old.start, fresh.start, fresh.first, fresh.end(), fade, stalled);
        }
        int offset = (int) (at - fresh.start);
        short[] mixed = crossfade(old.pcm.data, 0, fresh.pcm.data, offset * 2, fade);
        output.play(mixed, 0, mixed.length);
        fresh.pcm.dropFront(2 * (offset + fade));
        fresh.start = at + fade;
        old.decoder.close();
        current = fresh;
        next = null;
    }

    /**
     * A raised-cosine crossfade of {@code frames} stereo frames from {@code from} (starting at
     * sample {@code fromOffset}) into {@code to} (at {@code toOffset}).
     */
    static short[] crossfade(short[] from, int fromOffset, short[] to, int toOffset, int frames) {
        short[] mixed = new short[frames * 2];
        for (int i = 0; i < frames; i++) {
            double weight = 0.5 - 0.5 * Math.cos(Math.PI * i / frames);
            for (int c = 0; c < 2; c++) {
                double a = from[fromOffset + 2 * i + c];
                double b = to[toOffset + 2 * i + c];
                mixed[2 * i + c] = clamp(a * (1 - weight) + b * weight);
            }
        }
        return mixed;
    }

    /**
     * Converts 16-bit interleaved PCM between rates and channel counts: stereo to mono by
     * averaging, mono to stereo by copying, and the rate by linear interpolation (averaging when
     * the rate falls). Matches ResamplePCM in the Go reference.
     */
    static short[] resample(short[] pcm, int fromRate, int fromChannels, int toRate, int toChannels) {
        int frames = pcm.length / fromChannels;
        if (frames == 0) return new short[0];
        if (fromRate == toRate && fromChannels == toChannels) return pcm;
        int outFrames = (int) ((long) frames * toRate / fromRate);
        short[] out = new short[outFrames * toChannels];
        int step = fromRate > toRate ? (int) Math.ceil((double) fromRate / toRate) : 0;
        for (int i = 0; i < outFrames; i++) {
            double position = (double) i * fromRate / toRate;
            int base = (int) position;
            double fraction = position - base;
            int nextFrame = Math.min(base + 1, frames - 1);
            for (int c = 0; c < toChannels; c++) {
                double value;
                if (step > 0) {
                    value = 0;
                    for (int k = 0; k < step; k++) value += sample(pcm, fromChannels, toChannels, Math.min(base + k, frames - 1), c);
                    value /= step;
                } else {
                    value = sample(pcm, fromChannels, toChannels, base, c) * (1 - fraction)
                            + sample(pcm, fromChannels, toChannels, nextFrame, c) * fraction;
                }
                out[i * toChannels + c] = clamp(Math.round(value));
            }
        }
        return out;
    }

    private static double sample(short[] pcm, int fromChannels, int toChannels, int frame, int channel) {
        if (fromChannels == 2 && toChannels == 1) {
            return (pcm[2 * frame] + (double) pcm[2 * frame + 1]) / 2;
        }
        if (channel >= fromChannels) channel = fromChannels - 1;
        return pcm[frame * fromChannels + channel];
    }

    private static short clamp(double value) {
        return (short) Math.max(-32768, Math.min(32767, value));
    }

    /** Little-endian 16-bit PCM bytes as samples. */
    static short[] toSamples(byte[] pcm, int offset, int length) {
        short[] out = new short[length / 2];
        for (int i = 0; i < out.length; i++) {
            out[i] = (short) ((pcm[offset + 2 * i] & 0xFF) | (pcm[offset + 2 * i + 1] << 8));
        }
        return out;
    }

    /** A FLAC config record's STREAMINFO: sample rate and channels. */
    static final class FlacInfo {
        final int rate;
        final int channels;
        final int bitsPerSample;

        FlacInfo(int rate, int channels, int bitsPerSample) {
            this.rate = rate;
            this.channels = channels;
            this.bitsPerSample = bitsPerSample;
        }

        /** Parses "fLaC" followed by a STREAMINFO metadata block. */
        static FlacInfo parse(byte[] data, int offset, int length) throws IOException {
            if (length < 4 + 4 + 34 || data[offset] != 'f' || data[offset + 1] != 'L' || data[offset + 2] != 'a'
                    || data[offset + 3] != 'C') {
                throw new IOException("invalid FLAC stream config");
            }
            int blockType = data[offset + 4] & 0x7F;
            int blockLength = ((data[offset + 5] & 0xFF) << 16) | ((data[offset + 6] & 0xFF) << 8) | (data[offset + 7] & 0xFF);
            if (blockType != 0 || blockLength < 34) throw new IOException("FLAC stream config without STREAMINFO");
            int p = offset + 8 + 10; // after block sizes and frame sizes
            int rate = ((data[p] & 0xFF) << 12) | ((data[p + 1] & 0xFF) << 4) | ((data[p + 2] & 0xF0) >> 4);
            int channels = ((data[p + 2] & 0x0E) >> 1) + 1;
            int bits = (((data[p + 2] & 0x01) << 4) | ((data[p + 3] & 0xF0) >> 4)) + 1;
            if (rate <= 0 || channels > 2) throw new IOException("unsupported FLAC stream " + rate + " Hz, " + channels + " channels");
            return new FlacInfo(rate, channels, bits);
        }
    }
}
