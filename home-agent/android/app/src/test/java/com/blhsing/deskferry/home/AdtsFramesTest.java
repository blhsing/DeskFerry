package com.blhsing.deskferry.home;

import org.junit.Test;

import java.io.ByteArrayOutputStream;
import java.util.List;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;

public class AdtsFramesTest {
    /** An AAC-LC ADTS frame without CRC: 48 kHz stereo unless told otherwise, body filled with {@code fill}. */
    static byte[] frame(int length, int rateIndex, int channels, int fill) {
        byte[] out = new byte[length];
        out[0] = (byte) 0xFF;
        out[1] = (byte) 0xF1;
        out[2] = (byte) (0x40 | (rateIndex << 2) | ((channels >> 2) & 1));
        out[3] = (byte) (((channels & 3) << 6) | ((length >> 11) & 3));
        out[4] = (byte) (length >> 3);
        out[5] = (byte) (((length & 7) << 5) | 0x1F);
        out[6] = (byte) 0xFC;
        for (int i = 7; i < length; i++) out[i] = (byte) fill;
        return out;
    }

    static byte[] concat(byte[]... parts) {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        for (byte[] part : parts) out.write(part, 0, part.length);
        return out.toByteArray();
    }

    @Test
    public void parsesTheWorkPcStreamFormat() {
        AdtsFrames.Header header = AdtsFrames.parse(frame(371, 3, 2, 0x11), 0, 371);
        assertNotNull(header);
        assertEquals(48000, header.sampleRate);
        assertEquals(2, header.channels);
        assertEquals(371, header.frameLength);
        assertEquals(7, header.headerLength);
        assertEquals(1024, header.samples);
        assertEquals(21_333, header.durationUs());
    }

    @Test
    public void parsesLongFramesAndOtherRates() {
        AdtsFrames.Header header = AdtsFrames.parse(frame(3000, 4, 1, 0), 0, 3000);
        assertNotNull(header);
        assertEquals(44100, header.sampleRate);
        assertEquals(1, header.channels);
        assertEquals(3000, header.frameLength);
    }

    @Test
    public void rejectsNonAdtsData() {
        byte[] bad = frame(64, 3, 2, 0);
        bad[1] = (byte) 0xF7; // layer bits set
        assertNull(AdtsFrames.parse(bad, 0, bad.length));
        assertNull(AdtsFrames.parse(new byte[]{1, 2, 3, 4, 5, 6, 7, 8}, 0, 8));
        assertNull(AdtsFrames.parse(frame(64, 13, 2, 0), 0, 64)); // reserved sample rate index
        assertNull(AdtsFrames.parse(frame(64, 3, 0, 0), 0, 64)); // channel config in the stream
        assertNull(AdtsFrames.parse(frame(7, 3, 2, 0), 0, 7)); // no payload
        assertNull(AdtsFrames.parse(new byte[]{(byte) 0xFF, (byte) 0xF1}, 0, 2));
    }

    @Test
    public void splitsSeveralFramesInOneRecord() {
        byte[] a = frame(100, 3, 2, 0xAA);
        byte[] b = frame(250, 3, 2, 0xBB);
        byte[] c = frame(9, 3, 2, 0xCC);
        byte[] record = concat(new byte[]{0x14}, a, b, c);
        List<byte[]> frames = AdtsFrames.split(record, 1, record.length - 1);
        assertEquals(3, frames.size());
        assertArrayEquals(a, frames.get(0));
        assertArrayEquals(b, frames.get(1));
        assertArrayEquals(c, frames.get(2));
    }

    @Test
    public void skipsGarbageAndDropsTruncatedFrames() {
        byte[] a = frame(40, 3, 2, 0x01);
        byte[] b = frame(60, 3, 2, 0x02);
        byte[] truncated = java.util.Arrays.copyOf(frame(80, 3, 2, 0x03), 50);
        byte[] data = concat(new byte[]{0x00, (byte) 0xFF, 0x12}, a, new byte[]{0x55, 0x66}, b, truncated);
        List<byte[]> frames = AdtsFrames.split(data, 0, data.length);
        assertEquals(2, frames.size());
        assertArrayEquals(a, frames.get(0));
        assertArrayEquals(b, frames.get(1));
        assertEquals(0, AdtsFrames.split(new byte[0], 0, 0).size());
    }
}
