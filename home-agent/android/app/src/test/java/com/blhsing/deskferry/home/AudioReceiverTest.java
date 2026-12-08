package com.blhsing.deskferry.home;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import java.io.IOException;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import org.junit.Test;

public class AudioReceiverTest {
    /** A tagged record: tag, stream, position, data. */
    static byte[] tagged(int tag, int stream, long position, byte[] data) {
        byte[] out = new byte[AudioReceiver.RECORD_HEADER + data.length];
        out[0] = (byte) tag;
        out[1] = (byte) (stream >>> 8);
        out[2] = (byte) stream;
        for (int i = 0; i < 8; i++) out[3 + i] = (byte) (position >>> (56 - 8 * i));
        System.arraycopy(data, 0, out, AudioReceiver.RECORD_HEADER, data.length);
        return out;
    }

    static byte[] toBytes(short[] samples) {
        byte[] out = new byte[samples.length * 2];
        for (int i = 0; i < samples.length; i++) {
            out[2 * i] = (byte) samples[i];
            out[2 * i + 1] = (byte) (samples[i] >> 8);
        }
        return out;
    }

    /** 48 kHz stereo PCM of a chirp from frame start, as in the Go test. */
    static short[] tone(int start, int frames) {
        short[] out = new short[frames * 2];
        for (int i = 0; i < frames; i++) {
            double x = (start + i) / 48000.0;
            short value = (short) (9000 * Math.sin(2 * Math.PI * (300 * x + 40 * x * x)));
            out[2 * i] = value;
            out[2 * i + 1] = value;
        }
        return out;
    }

    @Test
    public void parsesTaggedRecords() throws IOException {
        byte[] record = tagged(AudioReceiver.TAG_FLAC, 0xFFFE, 0x0102030405060708L, new byte[]{9, 8, 7});
        byte[] framed = new byte[record.length + 1];
        System.arraycopy(record, 0, framed, 1, record.length);
        AudioReceiver.Record parsed = AudioReceiver.parse(framed, 1, record.length);
        assertEquals(AudioReceiver.TAG_FLAC, parsed.tag);
        assertEquals(0xFFFE, parsed.stream);
        assertEquals(0x0102030405060708L, parsed.position);
        assertEquals(3, parsed.dataLength);
        assertEquals(9, parsed.array[parsed.dataOffset]);
        try {
            AudioReceiver.parse(new byte[10], 0, 10);
            fail("parsed a short record");
        } catch (IOException expected) {
            // Rejected.
        }
    }

    @Test
    public void streamIdsWrapAround() {
        assertTrue(AudioReceiver.streamBefore(1, 2));
        assertFalse(AudioReceiver.streamBefore(2, 1));
        assertTrue(AudioReceiver.streamBefore(0xFFFF, 0));
        assertFalse(AudioReceiver.streamBefore(0, 0xFFFF));
    }

    @Test
    public void resamplesChannelsAndRates() {
        short[] mono = {100, 200, -300};
        assertArrayEquals(new short[]{100, 100, 200, 200, -300, -300}, AudioReceiver.resample(mono, 48000, 1, 48000, 2));
        short[] stereo = {100, 300, -100, -300};
        assertArrayEquals(new short[]{200, -200}, AudioReceiver.resample(stereo, 48000, 2, 48000, 1));
        // Up 24 kHz -> 48 kHz: linear interpolation between neighbours.
        short[] up = AudioReceiver.resample(new short[]{0, 1000, 2000}, 24000, 1, 48000, 1);
        assertArrayEquals(new short[]{0, 500, 1000, 1500, 2000, 2000}, up);
        // Down 48 kHz -> 24 kHz: averaging.
        short[] down = AudioReceiver.resample(new short[]{0, 1000, 2000, 3000}, 48000, 1, 24000, 1);
        assertArrayEquals(new short[]{500, 2500}, down);
        // 32 kHz stereo -> 48 kHz stereo: 2 frames become 3.
        assertEquals(6, AudioReceiver.resample(new short[]{1, 1, 2, 2}, 32000, 2, 48000, 2).length);
        short[] same = {1, 2};
        assertTrue(same == AudioReceiver.resample(same, 48000, 2, 48000, 2));
        assertEquals(0, AudioReceiver.resample(new short[0], 24000, 1, 48000, 2).length);
        // Clamped, not wrapped.
        assertArrayEquals(new short[]{32767, 32767}, AudioReceiver.resample(new short[]{32767}, 48000, 1, 48000, 2));
    }

    @Test
    public void crossfadeIsARaisedCosine() {
        short[] from = new short[2 * 4];
        short[] to = new short[2 * 4];
        Arrays.fill(from, (short) 1000);
        Arrays.fill(to, (short) -1000);
        short[] mixed = AudioReceiver.crossfade(from, 0, to, 0, 4);
        // weights 0, 0.146, 0.5, 0.854
        assertEquals(1000, mixed[0]);
        assertEquals(707, mixed[2]);
        assertEquals(0, mixed[4]);
        assertEquals(-707, mixed[6]);
        assertEquals(mixed[6], mixed[7]);
    }

    @Test
    public void parsesFlacStreamInfo() throws IOException {
        byte[] config = new byte[4 + 4 + 34];
        config[0] = 'f';
        config[1] = 'L';
        config[2] = 'a';
        config[3] = 'C';
        config[4] = (byte) 0x80; // last metadata block, STREAMINFO
        config[7] = 34;
        // min/max block 960, frame sizes 0, then 48000 Hz, 2 channels, 16 bits.
        config[8] = 0x03;
        config[9] = (byte) 0xC0;
        config[10] = 0x03;
        config[11] = (byte) 0xC0;
        int rate = 48000, channels = 2, bits = 16;
        long packed = ((long) rate << 44) | ((long) (channels - 1) << 41) | ((long) (bits - 1) << 36);
        for (int i = 0; i < 8; i++) config[18 + i] = (byte) (packed >>> (56 - 8 * i));
        AudioReceiver.FlacInfo info = AudioReceiver.FlacInfo.parse(config, 0, config.length);
        assertEquals(48000, info.rate);
        assertEquals(2, info.channels);
        assertEquals(16, info.bitsPerSample);
        config[0] = 'x';
        try {
            AudioReceiver.FlacInfo.parse(config, 0, config.length);
            fail("parsed a config without fLaC");
        } catch (IOException expected) {
            // Rejected.
        }
    }

    /** Passes PCM through at its own rate and channels, stamped as the record was. */
    static final class PassThrough implements AudioReceiver.StreamDecoder {
        final int rate;
        final int channels;
        boolean closed;

        PassThrough(int rate, int channels) {
            this.rate = rate;
            this.channels = channels;
        }

        @Override
        public AudioReceiver.Decoded decode(int tag, byte[] data, int offset, int length, long stamp) {
            return new AudioReceiver.Decoded(AudioReceiver.toSamples(data, offset, length), rate, channels, stamp);
        }

        @Override
        public void close() {
            closed = true;
        }
    }

    /**
     * Streams 48 kHz stereo sound to a receiver as a Work PC does: each stream stamped, a new
     * stream given the last 100 ms first, and an old stream kept 500 ms after a newer one starts.
     * Its stand-in codecs pass PCM through with a delay (frames of silence first) in blocks.
     */
    static final class Sender {
        final AudioReceiver receiver;
        final List<short[]> history = new ArrayList<>();
        final List<Live> streams = new ArrayList<>();
        long position;
        int nextId;

        static final class Live {
            final int id;
            final int block;
            final short[] pending;
            int pendingLength;
            long stamp;
            long until = -1;

            Live(int id, int delay, int block, long first) {
                this.id = id;
                this.block = block;
                this.pending = new short[2 * (delay + 48000)];
                this.pendingLength = 2 * delay; // the codec's delay: silence first
                this.stamp = first - delay;
            }
        }

        Sender(AudioReceiver receiver) {
            this.receiver = receiver;
        }

        void open(int delay, int block) throws IOException {
            int historyFrames = 0;
            for (short[] h : history) historyFrames += h.length / 2;
            for (Live s : streams) if (s.until < 0) s.until = position + 500 * 48;
            Live s = new Live(++nextId, delay, block, position - historyFrames);
            streams.add(s);
            for (short[] h : history) encode(s, h);
        }

        void push(short[] pcm) throws IOException {
            List<Live> kept = new ArrayList<>();
            for (Live s : streams) {
                if (s.until >= 0 && position >= s.until) continue;
                kept.add(s);
                encode(s, pcm);
            }
            streams.clear();
            streams.addAll(kept);
            position += pcm.length / 2;
            history.add(pcm);
            int frames = 0;
            for (short[] h : history) frames += h.length / 2;
            while (frames - history.get(0).length / 2 >= 4800) frames -= history.remove(0).length / 2;
        }

        private void encode(Live s, short[] pcm) throws IOException {
            System.arraycopy(pcm, 0, s.pending, s.pendingLength, pcm.length);
            s.pendingLength += pcm.length;
            while (s.pendingLength >= 2 * s.block) {
                short[] block = Arrays.copyOf(s.pending, 2 * s.block);
                System.arraycopy(s.pending, 2 * s.block, s.pending, 0, s.pendingLength - 2 * s.block);
                s.pendingLength -= 2 * s.block;
                byte[] record = tagged(AudioReceiver.TAG_AAC, s.id, s.stamp, toBytes(block));
                s.stamp += s.block;
                receiver.add(record, 0, record.length);
            }
        }
    }

    /** A steady 1 kHz tone that stops and starts at irregular moments. */
    static short burst(long frame) {
        if ((frame / 7919) % 3 == 0) return 0;
        return (short) Math.round(8000 * Math.sin(2 * Math.PI * 1000 * frame / 48000.0));
    }

    /**
     * Mirrors TestAudioReceiverSwitchesInSilenceAndSteadyTones: switches between stand-in codecs
     * of different delays and block sizes land in silence and mid-tone, where matching by sound
     * cannot tell one cycle from the next. The first stream has no delay, so played frame i must
     * be source frame i, across every switch.
     */
    @Test
    public void switchesAtTheStamps() throws IOException {
        int[][] codecs = {{0, 960}, {1024, 1024}, {0, 1024}, {2048, 1024}, {0, 960}, {3000, 512}, {0, 1024}};
        List<Short> played = new ArrayList<>();
        List<PassThrough> decoders = new ArrayList<>();
        AudioReceiver receiver = new AudioReceiver((tag, data, offset, length) -> {
            PassThrough decoder = new PassThrough(48000, 2);
            decoders.add(decoder);
            return decoder;
        }, (samples, offset, length) -> {
            for (int i = 0; i < length; i++) played.add(samples[offset + i]);
        });
        List<Boolean> stalls = new ArrayList<>();
        receiver.switchListener = (at, oldStart, freshStart, freshFirst, freshEnd, fade, stalled) -> stalls.add(stalled);
        Sender sender = new Sender(receiver);
        int every = 20160;
        int total = every * (codecs.length + 1);
        int next = 0;
        for (int frame = 0; frame < total; frame += 480) {
            if (frame % every == 0 && next < codecs.length) {
                sender.open(codecs[next][0], codecs[next][1]);
                next++;
            }
            short[] pcm = new short[2 * 480];
            for (int i = 0; i < 480; i++) pcm[2 * i] = pcm[2 * i + 1] = burst(frame + i);
            sender.push(pcm);
        }
        assertEquals(codecs.length - 1, stalls.size());
        assertFalse("a switch missed its moment: " + stalls, stalls.contains(true));
        assertEquals(codecs.length, receiver.currentStream());
        assertTrue("old decoders are closed", decoders.get(0).closed && decoders.get(1).closed);
        int frames = played.size() / 2;
        assertTrue("played " + frames + " of " + total, frames >= total - 12000);
        for (int i = 0; i < frames; i++) {
            int difference = played.get(2 * i) - burst(i);
            if (Math.abs(difference) > 1) fail("frame " + i + " is " + played.get(2 * i) + ", source " + burst(i) + ": the sound moved");
        }
    }

    /** Lost records leave silence where they were; the sound after them stays at its stamps. */
    @Test
    public void keepsLostRecordsInPlace() throws IOException {
        List<Short> played = new ArrayList<>();
        AudioReceiver receiver = new AudioReceiver((tag, data, offset, length) -> new PassThrough(48000, 2),
                (samples, offset, length) -> {
                    for (int i = 0; i < length; i++) played.add(samples[offset + i]);
                });
        for (int frame = 0; frame < 96000; frame += 960) {
            if (frame >= 48000 && frame < 48000 + 9600) continue; // lost
            short[] pcm = new short[2 * 960];
            for (int i = 0; i < 960; i++) pcm[2 * i] = pcm[2 * i + 1] = burst(frame + i);
            byte[] record = tagged(AudioReceiver.TAG_AAC, 1, frame, toBytes(pcm));
            receiver.add(record, 0, record.length);
        }
        for (int i = 0; i < played.size() / 2; i++) {
            boolean lost = i >= 48000 && i < 48000 + 9600;
            short want = lost ? 0 : burst(i);
            if (played.get(2 * i) != want) fail("frame " + i + " is " + played.get(2 * i) + ", want " + want);
        }
    }

    @Test
    public void holdsBackNinetyMilliseconds() throws IOException {
        int[] playedFrames = new int[1];
        AudioReceiver receiver = new AudioReceiver((tag, data, offset, length) -> new PassThrough(48000, 2),
                (samples, offset, length) -> playedFrames[0] += length / 2);
        byte[] record = tagged(AudioReceiver.TAG_AAC, 1, 0, toBytes(tone(0, 4800)));
        receiver.add(record, 0, record.length);
        assertEquals(4800 - AudioReceiver.HOLD, playedFrames[0]);
    }

    /**
     * Replays the decoded streams the Go sweep test recorded with their stamps (run it with
     * DESKFERRY_AUDIO_DUMP set) and checks every switch keeps the sweep in place, also when each
     * stream's first codec frame is dropped, as decoders that discard priming do. Skipped
     * without the recording.
     */
    @Test
    public void replayedRealSwitchesKeepTheSoundInPlace() throws IOException {
        String path = System.getenv("DESKFERRY_AUDIO_DUMP");
        org.junit.Assume.assumeTrue("set DESKFERRY_AUDIO_DUMP to a recording", path != null && !path.isEmpty());
        byte[] bytes = java.nio.file.Files.readAllBytes(java.nio.file.Paths.get(path));
        for (boolean dropFirst : new boolean[]{false, true}) {
            java.nio.ByteBuffer dump = java.nio.ByteBuffer.wrap(bytes).order(java.nio.ByteOrder.LITTLE_ENDIAN);
            short[][] pending = new short[1][];
            long[] pendingStamp = new long[1];
            List<Short> played = new ArrayList<>();
            AudioReceiver receiver = new AudioReceiver((tag, data, offset, length) -> new AudioReceiver.StreamDecoder() {
                boolean first = true;

                @Override
                public AudioReceiver.Decoded decode(int t, byte[] d, int o, int l, long stamp) {
                    short[] pcm = pending[0];
                    long at = pendingStamp[0];
                    if (pcm.length > 0 && first) {
                        // Only the stream's first decoded codec frame (at most 2048 frames at
                        // 48 kHz) is priming.
                        first = false;
                        if (dropFirst) {
                            int drop = Math.min(2048, pcm.length / 2);
                            pcm = Arrays.copyOfRange(pcm, 2 * drop, pcm.length);
                            at += drop;
                        }
                    }
                    return new AudioReceiver.Decoded(pcm, 48000, 2, at);
                }

                @Override
                public void close() {}
            }, (samples, offset, length) -> {
                for (int i = 0; i < length; i++) played.add(samples[offset + i]);
            });
            List<Boolean> stalls = new ArrayList<>();
            List<String> log = new ArrayList<>();
            receiver.switchListener = (at, oldStart, freshStart, freshFirst, freshEnd, fade, stalled) -> {
                stalls.add(stalled);
                log.add(at + "/" + freshStart + "/" + freshFirst + "/" + freshEnd + (stalled ? "!" : ""));
            };
            int records = 0;
            while (dump.remaining() > 0) {
                records++;
                int id = dump.getShort() & 0xFFFF;
                long stamp = dump.getLong();
                short[] pcm = new short[dump.getInt()];
                dump.asShortBuffer().get(pcm);
                dump.position(dump.position() + 2 * pcm.length);
                pending[0] = pcm;
                pendingStamp[0] = stamp;
                byte[] record = tagged(AudioReceiver.TAG_AAC, id, stamp, new byte[1]);
                receiver.add(record, 0, record.length);
            }
            double[] mono = new double[played.size() / 2];
            for (int i = 0; i < mono.length; i++) mono[i] = (played.get(2 * i) + (double) played.get(2 * i + 1)) / 2;
            int position = 0;
            double best = -2;
            for (int o = 0; o < 4 * 48000; o++) {
                double c = sweepScore(mono, 12000, o);
                if (c > best) {
                    best = c;
                    position = o;
                }
            }
            int worst = 0;
            for (int at = 12000; at + 2400 <= mono.length; at += 960) {
                int found = position;
                double score = -2;
                for (int o = position - 8; o <= position + 8; o++) {
                    double c = sweepScore(mono, at, o);
                    if (c > score) {
                        score = c;
                        found = o;
                    }
                }
                if (score < 0.9) {
                    for (int o = position - 6000; o <= position + 6000; o++) {
                        double c = sweepScore(mono, at, o);
                        if (c > score) {
                            score = c;
                            found = o;
                        }
                    }
                }
                worst = Math.max(worst, Math.abs(found - position));
                position = found;
            }
            String run = dropFirst ? "first frames dropped: " : "";
            assertEquals(run + "switches after " + records + " records, current " + receiver.currentStream() + ": " + log, 16, stalls.size());
            assertFalse(run + "a switch missed its moment: " + stalls, stalls.contains(true));
            // Low tiers' coding noise moves the estimate by a few frames; a misaligned switch
            // moves it by hundreds.
            assertTrue(run + "played " + mono.length + " frames; the sound moved by up to " + worst + " frames",
                    worst <= 8 && mono.length > 48000 * 20);
        }
    }

    /** Normalised correlation of 2400 played frames from {@code at} with the Go test's sweep. */
    private static double sweepScore(double[] mono, int at, int offset) {
        double pr = 0, rr = 0, pp = 0;
        for (int i = at; i < at + 2400; i += 2) {
            double t = (i + offset) / 48000.0;
            double r = Math.sin(2 * Math.PI * 600 * t - 1200 * Math.cos(Math.PI * t / 2));
            pr += mono[i] * r;
            rr += r * r;
            pp += mono[i] * mono[i];
        }
        return pr / Math.sqrt(rr * pp + 1e-9);
    }
}
