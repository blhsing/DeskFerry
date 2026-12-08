package com.blhsing.deskferry.home;

import java.io.IOException;
import java.util.Arrays;

/**
 * Turns tagged audio records (0x17, see "Adaptive audio" in docs/screen-live-protocol.md) into a
 * continuous 48 kHz stereo stream. It decodes each stream and, when the Work PC switches tiers,
 * lines the new stream up with the old one by their sound and crossfades, so the switch cannot
 * be heard. A port of {@code AudioReceiver} in internal/screenview/live_audio_tiers.go; kept free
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

    // Tiers reach the viewer with different delays (their codecs' own plus the frames encoders
    // and decoders wait for), so a new stream can run up to about 80 ms ahead of or behind the
    // old one. See the Go reference for the measurements behind these values.

    /**
     * Decoded audio kept back (frames, 90 ms) so a switch can crossfade from it even into a new
     * stream that is behind.
     */
    static final int HOLD = 4320;
    /** How much of the old stream is matched against the new one (frames, 100 ms). */
    static final int MATCH = 4800;
    /**
     * How far before the old stream's newest audio the matched stretch ends (frames, 100 ms), so
     * a new stream that is behind has it too.
     */
    static final int SLACK = 4800;
    /** How much of the new stream must be decoded to switch (frames, 280 ms). */
    static final int NEED = 13440;
    /** How much more of the new stream to wait for when the streams did not match yet. */
    static final int RETRY = 960;
    /** When to stop waiting for a match (frames of the new stream, 500 ms). */
    static final int GIVE_UP = 24000;
    /** The normalised correlation a match needs. */
    static final double MATCH_SCORE = 0.8;
    /** Crossfade length (frames, 20 ms). */
    static final int FADE = 960;
    /** align() results that are not a frame. */
    static final int NO_MATCH = Integer.MIN_VALUE;
    static final int SILENT = Integer.MIN_VALUE + 1;

    /** One decoded piece of a stream. */
    static final class Decoded {
        static final Decoded EMPTY = new Decoded(new short[0], OUTPUT_RATE, OUTPUT_CHANNELS);
        /** 16-bit interleaved PCM. */
        final short[] pcm;
        final int rate;
        final int channels;

        Decoded(short[] pcm, int rate, int channels) {
            this.pcm = pcm;
            this.rate = rate;
            this.channels = channels;
        }
    }

    /** Decodes one stream's records. */
    interface StreamDecoder {
        Decoded decode(int tag, byte[] data, int offset, int length) throws IOException;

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
        /** Frames decoded so far. */
        long received;

        Stream(int id, StreamDecoder decoder) {
            this.id = id;
            this.decoder = decoder;
        }
    }

    /** Hears how each switch lined up; tests set it. */
    interface SwitchListener {
        void switched(int played, int held, int fresh, int start, int continueAt, int fade);
    }

    private final DecoderFactory factory;
    private final Output output;
    private Stream current;
    private Stream next;
    /** The last MATCH + SLACK frames given to the output. */
    private final Samples played = new Samples();
    /** Frames of the new stream the next attempt to switch waits for. */
    private int nextTry;
    /** Frames the old stream had decoded at the last attempt. */
    private long oldReceived;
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
            stream = new Stream(id, decoder);
            if (current == null) {
                current = stream;
            } else {
                if (next != null) next.decoder.close();
                next = stream;
                nextTry = NEED;
            }
        }
        Decoded decoded = stream.decoder.decode(parsed.tag, parsed.array, parsed.dataOffset, parsed.dataLength);
        if (decoded != null && decoded.pcm.length > 0) {
            short[] pcm = resample(decoded.pcm, decoded.rate, decoded.channels, OUTPUT_RATE, OUTPUT_CHANNELS);
            stream.pcm.append(pcm, 0, pcm.length);
            stream.received += pcm.length / 2;
        }
        if (next != null && next.pcm.frames() >= nextTry) switchStreams();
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
        play(current.pcm.data, 0, out);
        current.pcm.dropFront(out);
    }

    private void play(short[] samples, int offset, int count) {
        if (count <= 0) return;
        played.append(samples, offset, count);
        int keep = (MATCH + SLACK) * 2;
        if (played.length > keep) played.dropFront(played.length - keep);
        output.play(samples, offset, count);
    }

    /** Finds where the new stream continues what was played, and crossfades into it. */
    private void switchStreams() {
        Stream old = current;
        Stream fresh = next;
        // The reference is what was played followed by the old stream's held samples; the new
        // stream should contain the same sound.
        short[] reference = new short[played.length + old.pcm.length];
        System.arraycopy(played.data, 0, reference, 0, played.length);
        System.arraycopy(old.pcm.data, 0, reference, played.length, old.pcm.length);
        int start = align(reference, reference.length, fresh.pcm.data, fresh.pcm.length);
        // start is the frame in fresh matching the reference's first frame; the held samples
        // begin played.frames() later.
        int continueAt = start + played.frames();
        int fade = Math.min(FADE, old.pcm.frames());
        boolean matched = start != NO_MATCH && start != SILENT && continueAt >= 0 && continueAt + fade <= fresh.pcm.frames();
        boolean oldFlowing = nextTry == NEED || old.received > oldReceived;
        if (!matched && start != SILENT && fresh.pcm.frames() < GIVE_UP && oldFlowing) {
            // Not lined up yet (the new stream may still be warming up, or be behind): keep
            // playing the old stream and try again with more of the new one.
            nextTry = fresh.pcm.frames() + RETRY;
            oldReceived = old.received;
            return;
        }
        if (!matched) {
            // No usable match (for example silence): cut at the end of the held audio, which is
            // inaudible in silence.
            continueAt = Math.max(0, Math.min(fresh.pcm.frames() - fade, played.frames()));
        }
        if (switchListener != null) {
            switchListener.switched(played.frames(), old.pcm.frames(), fresh.pcm.frames(), start, continueAt, fade);
        }
        short[] mixed = crossfade(old.pcm.data, 0, fresh.pcm.data, continueAt * 2, fade);
        play(mixed, 0, mixed.length);
        fresh.pcm.dropFront(2 * (continueAt + fade));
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
     * Returns the frame of {@code candidate} where {@code reference} starts, by normalised
     * cross-correlation of their mono mixes over the MATCH frames of the reference that end SLACK
     * frames before its end; NO_MATCH when they do not match, SILENT when the sound is too quiet
     * to line up. Both are interleaved stereo.
     */
    static int align(short[] reference, int referenceLength, short[] candidate, int candidateLength) {
        double[] ref = monoMix(reference, referenceLength);
        double[] cand = monoMix(candidate, candidateLength);
        int end = ref.length - SLACK;
        if (end <= 0 || cand.length < MATCH) return NO_MATCH;
        int windowStart = Math.max(0, end - MATCH);
        int window = end - windowStart;
        double windowEnergy = 0;
        for (int i = 0; i < window; i++) windowEnergy += ref[windowStart + i] * ref[windowStart + i];
        if (windowEnergy < window * 100.0) return SILENT;
        int best = NO_MATCH;
        double bestScore = MATCH_SCORE;
        // Running energy of the candidate window.
        double energy = 0;
        for (int i = 0; i < window; i++) energy += cand[i] * cand[i];
        for (int lag = 0; lag + window <= cand.length; lag++) {
            if (lag > 0) {
                double out = cand[lag - 1];
                double in = cand[lag + window - 1];
                energy += in * in - out * out;
            }
            if (energy <= 0) continue;
            double dot = 0;
            for (int i = 0; i < window; i++) dot += ref[windowStart + i] * cand[lag + i];
            double score = dot / Math.sqrt(windowEnergy * energy);
            if (score > bestScore) {
                best = lag;
                bestScore = score;
            }
        }
        return best == NO_MATCH ? NO_MATCH : best - windowStart;
    }

    private static double[] monoMix(short[] samples, int length) {
        double[] out = new double[length / 2];
        for (int i = 0; i < out.length; i++) out[i] = (samples[2 * i] + (double) samples[2 * i + 1]) / 2;
        return out;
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
