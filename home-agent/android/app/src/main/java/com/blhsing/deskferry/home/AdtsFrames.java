package com.blhsing.deskferry.home;

import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;

/**
 * ADTS AAC framing for the live screen audio record (0x14): parses frame headers and splits a
 * record payload into whole frames. Kept free of Android APIs so it can be unit tested on the JVM.
 */
final class AdtsFrames {
    static final int MIN_HEADER = 7;
    private static final int[] SAMPLE_RATES = {
            96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350};

    private AdtsFrames() {
    }

    /** One parsed ADTS header. */
    static final class Header {
        final int sampleRate;
        final int channels;
        /** Length of the whole frame, header included. */
        final int frameLength;
        final int headerLength;
        /** PCM samples per channel the frame decodes to. */
        final int samples;

        Header(int sampleRate, int channels, int frameLength, int headerLength, int samples) {
            this.sampleRate = sampleRate;
            this.channels = channels;
            this.frameLength = frameLength;
            this.headerLength = headerLength;
            this.samples = samples;
        }

        /** Playing time of the frame in microseconds. */
        long durationUs() {
            return samples * 1_000_000L / sampleRate;
        }
    }

    /** Whether an ADTS sync word starts at {@code offset}. */
    static boolean sync(byte[] data, int offset, int end) {
        return end - offset >= 2 && (data[offset] & 0xFF) == 0xFF && (data[offset + 1] & 0xF6) == 0xF0;
    }

    /** Parses the header at {@code offset}; returns null when it is not a usable ADTS header. */
    static Header parse(byte[] data, int offset, int length) {
        int end = offset + length;
        if (length < MIN_HEADER || !sync(data, offset, end)) return null;
        boolean protectionAbsent = (data[offset + 1] & 0x01) != 0;
        int headerLength = protectionAbsent ? 7 : 9;
        int rateIndex = (data[offset + 2] >> 2) & 0x0F;
        if (rateIndex >= SAMPLE_RATES.length) return null;
        int channels = ((data[offset + 2] & 0x01) << 2) | ((data[offset + 3] >> 6) & 0x03);
        int frameLength = ((data[offset + 3] & 0x03) << 11) | ((data[offset + 4] & 0xFF) << 3) | ((data[offset + 5] >> 5) & 0x07);
        int blocks = (data[offset + 6] & 0x03) + 1;
        if (channels <= 0 || frameLength <= headerLength) return null;
        return new Header(SAMPLE_RATES[rateIndex], channels, frameLength, headerLength, 1024 * blocks);
    }

    /**
     * Splits a payload of one or more ADTS frames into copies of the whole frames. Bytes before a
     * sync word are skipped; a truncated last frame is dropped.
     */
    static List<byte[]> split(byte[] data, int offset, int length) {
        ArrayList<byte[]> frames = new ArrayList<>(2);
        int end = offset + length;
        int pos = offset;
        while (end - pos >= MIN_HEADER) {
            Header header = parse(data, pos, end - pos);
            if (header == null) {
                pos++;
                while (pos < end && !sync(data, pos, end)) pos++;
                continue;
            }
            if (header.frameLength > end - pos) break;
            frames.add(Arrays.copyOfRange(data, pos, pos + header.frameLength));
            pos += header.frameLength;
        }
        return frames;
    }
}
