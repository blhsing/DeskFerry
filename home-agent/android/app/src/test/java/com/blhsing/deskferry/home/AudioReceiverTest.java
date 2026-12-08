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
    public void alignFindsWhereTheReferenceStarts() {
        short[] candidate = tone(0, 12000);
        // The reference is the tone from frame 3000: it starts at frame 3000 of the candidate.
        short[] reference = tone(3000, 6000);
        assertEquals(3000, AudioReceiver.align(reference, reference.length, candidate, candidate.length));
        // A candidate that lags by codec delay: 700 frames of silence first.
        short[] delayed = new short[candidate.length + 1400];
        System.arraycopy(candidate, 0, delayed, 1400, candidate.length);
        assertEquals(3700, AudioReceiver.align(reference, reference.length, delayed, delayed.length));
    }

    @Test
    public void alignGivesUpOnSilenceOrUnrelatedSound() {
        short[] silence = new short[2 * 6000];
        short[] candidate = tone(0, 12000);
        assertEquals(AudioReceiver.SILENT, AudioReceiver.align(silence, silence.length, candidate, candidate.length));
        short[] noise = new short[2 * 12000];
        java.util.Random random = new java.util.Random(1);
        for (int i = 0; i < noise.length; i++) noise[i] = (short) (random.nextGaussian() * 5000);
        short[] reference = tone(0, 6000);
        assertEquals(AudioReceiver.NO_MATCH, AudioReceiver.align(reference, reference.length, noise, noise.length));
        // A candidate shorter than the matched stretch cannot hold it.
        short[] brief = tone(0, AudioReceiver.MATCH - 1);
        assertEquals(AudioReceiver.NO_MATCH, AudioReceiver.align(candidate, candidate.length, brief, brief.length));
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

    /** Passes PCM through at its own rate and channels, as the Go test's fake decoder. */
    static final class PassThrough implements AudioReceiver.StreamDecoder {
        final int rate;
        final int channels;
        boolean closed;

        PassThrough(int rate, int channels) {
            this.rate = rate;
            this.channels = channels;
        }

        @Override
        public AudioReceiver.Decoded decode(int tag, byte[] data, int offset, int length) {
            return new AudioReceiver.Decoded(AudioReceiver.toSamples(data, offset, length), rate, channels);
        }

        @Override
        public void close() {
            closed = true;
        }
    }

    /** A codec stand-in: resamples the 48 kHz stereo input to its format and adds a start-up delay. */
    static final class FakeCodec {
        final int rate;
        final int channels;
        final int delay;
        int pending;

        FakeCodec(int rate, int channels, int delay) {
            this.rate = rate;
            this.channels = channels;
            this.delay = delay;
        }

        short[] encode(short[] pcm48) {
            short[] pcm = AudioReceiver.resample(pcm48, 48000, 2, rate, channels);
            if (pending < delay) {
                int lead = delay - pending;
                pending += lead;
                short[] out = new short[lead * channels + pcm.length];
                System.arraycopy(pcm, 0, out, lead * channels, pcm.length);
                pcm = out;
            }
            return pcm;
        }
    }

    /**
     * Mirrors TestAudioReceiverSwitchesWithoutAGap: a chirp streamed through several tier
     * switches, with different codec delays and to 24 kHz mono and back, must play with neither a
     * gap nor a jump.
     */
    @Test
    public void switchesWithoutAGap() throws IOException {
        int[][] tiers = {{48000, 2, 1024}, {48000, 2, 2600}, {24000, 1, 700}, {48000, 2, 0}};
        List<Short> played = new ArrayList<>();
        Map<Integer, int[]> formats = new HashMap<>();
        int[] current = new int[1];
        List<PassThrough> decoders = new ArrayList<>();
        AudioReceiver receiver = new AudioReceiver((tag, data, offset, length) -> {
            int[] f = formats.get(current[0]);
            PassThrough decoder = new PassThrough(f[0], f[1]);
            decoders.add(decoder);
            return decoder;
        }, (samples, offset, length) -> {
            for (int i = 0; i < length; i++) played.add(samples[offset + i]);
        });
        List<String> switches = new ArrayList<>();
        receiver.switchListener = (p, held, fresh, start, continueAt, fade) ->
                switches.add("played=" + p + " held=" + held + " fresh=" + fresh + " start=" + start + " continueAt=" + continueAt);

        final class Live {
            final int id;
            final FakeCodec codec;
            int until = -1;

            Live(int id, FakeCodec codec) {
                this.id = id;
                this.codec = codec;
            }
        }
        List<Live> streams = new ArrayList<>();
        int chunk = 480;
        int total = 48000 * 6;
        int switchEvery = 48000;
        int overlap = 500 * 48;
        int next = 0;
        for (int frame = 0; frame < total; frame += chunk) {
            if (frame % switchEvery == 0 && next < tiers.length) {
                int[] f = tiers[next];
                int id = next + 1;
                formats.put(id, f);
                for (Live s : streams) if (s.until < 0) s.until = frame + overlap;
                streams.add(new Live(id, new FakeCodec(f[0], f[1], f[2])));
                next++;
            }
            short[] pcm = tone(frame, chunk);
            List<Live> kept = new ArrayList<>();
            for (Live s : streams) {
                if (s.until >= 0 && frame >= s.until) continue;
                kept.add(s);
                current[0] = s.id;
                byte[] record = tagged(AudioReceiver.TAG_AAC, s.id, frame, toBytes(s.codec.encode(pcm)));
                receiver.add(record, 0, record.length);
            }
            streams = kept;
        }
        // Late records of an older stream are ignored.
        byte[] late = tagged(AudioReceiver.TAG_AAC, 1, total, toBytes(tone(0, chunk)));
        int before = played.size();
        receiver.add(late, 0, late.length);
        assertEquals(before, played.size());
        assertEquals(4, receiver.currentStream());
        assertEquals(switches.toString(), 3, switches.size());
        assertTrue("old decoders are closed", decoders.get(0).closed && decoders.get(1).closed && decoders.get(2).closed);

        int frames = played.size() / 2;
        assertTrue("played " + frames + " frames of " + total + ": audio was lost", frames >= total - 6000);
        double maxStep = 2 * Math.PI * (300 + 80 * 6) / 48000.0 * 9000; // the chirp's largest natural step
        double worst = 0;
        for (int i = 4001; i < frames; i++) {
            double step = Math.abs(played.get(2 * i) - (double) played.get(2 * (i - 1)));
            worst = Math.max(worst, step);
        }
        assertTrue("a switch was audible: a step of " + worst + " against the tone's " + maxStep + "; " + switches,
                worst <= maxStep * 2.5);
    }

    @Test
    public void silentSwitchCutsAtTheEndOfTheHeldSound() throws IOException {
        Map<Integer, int[]> formats = new HashMap<>();
        formats.put(1, new int[]{48000, 2});
        formats.put(2, new int[]{24000, 1});
        int[] current = new int[1];
        List<Integer> continueAts = new ArrayList<>();
        int[] playedFrames = new int[1];
        AudioReceiver receiver = new AudioReceiver((tag, data, offset, length) -> {
            int[] f = formats.get(current[0]);
            return new PassThrough(f[0], f[1]);
        }, (samples, offset, length) -> playedFrames[0] += length / 2);
        receiver.switchListener = (p, held, fresh, start, continueAt, fade) -> {
            assertEquals(AudioReceiver.SILENT, start);
            continueAts.add(continueAt);
        };
        for (int frame = 0; frame < 48000; frame += 480) {
            current[0] = 1;
            byte[] a = tagged(AudioReceiver.TAG_AAC, 1, frame, new byte[480 * 4]);
            receiver.add(a, 0, a.length);
            if (frame >= 24000) {
                current[0] = 2;
                byte[] b = tagged(AudioReceiver.TAG_AAC, 2, frame, new byte[240 * 2]);
                receiver.add(b, 0, b.length);
            }
        }
        assertEquals(1, continueAts.size());
        assertEquals(2, receiver.currentStream());
        assertEquals(AudioReceiver.MATCH + AudioReceiver.SLACK, (int) continueAts.get(0)); // the played history's length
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
     * Replays the decoded streams the Go sweep test recorded (run it with DESKFERRY_AUDIO_DUMP
     * set) and checks every switch keeps the sweep in place. Skipped without the recording.
     */
    @Test
    public void replayedRealSwitchesKeepTheSoundInPlace() throws IOException {
        String path = System.getenv("DESKFERRY_AUDIO_DUMP");
        org.junit.Assume.assumeTrue("set DESKFERRY_AUDIO_DUMP to a recording", path != null && !path.isEmpty());
        java.nio.ByteBuffer dump = java.nio.ByteBuffer.wrap(java.nio.file.Files.readAllBytes(java.nio.file.Paths.get(path)))
                .order(java.nio.ByteOrder.LITTLE_ENDIAN);
        short[][] pending = new short[1][];
        List<Short> played = new ArrayList<>();
        AudioReceiver receiver = new AudioReceiver((tag, data, offset, length) -> new AudioReceiver.StreamDecoder() {
            @Override
            public AudioReceiver.Decoded decode(int t, byte[] d, int o, int l) {
                return new AudioReceiver.Decoded(pending[0], 48000, 2);
            }

            @Override
            public void close() {}
        }, (samples, offset, length) -> {
            for (int i = 0; i < length; i++) played.add(samples[offset + i]);
        });
        List<Integer> starts = new ArrayList<>();
        receiver.switchListener = (p, held, fresh, start, continueAt, fade) -> starts.add(start);
        while (dump.remaining() > 0) {
            int id = dump.getShort() & 0xFFFF;
            short[] pcm = new short[dump.getInt()];
            dump.asShortBuffer().get(pcm);
            dump.position(dump.position() + 2 * pcm.length);
            pending[0] = pcm;
            byte[] record = tagged(AudioReceiver.TAG_AAC, id, 0, new byte[1]);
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
        // Every switch found where the new stream continues (the recording switches 16 times).
        assertEquals(16, starts.size());
        for (int start : starts) assertTrue("a switch did not line up: " + starts, start != AudioReceiver.NO_MATCH && start != AudioReceiver.SILENT);
        // Low tiers' coding noise moves the estimate by a few frames; a misaligned switch moves
        // it by hundreds.
        assertTrue("played " + mono.length + " frames; the sound moved by up to " + worst + " frames", worst <= 8 && mono.length > 48000 * 20);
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
