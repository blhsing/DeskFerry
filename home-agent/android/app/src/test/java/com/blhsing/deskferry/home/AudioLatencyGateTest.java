package com.blhsing.deskferry.home;

import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class AudioLatencyGateTest {
    @Test
    public void admitsAudioUpToTheLimit() {
        AudioLatencyGate gate = new AudioLatencyGate(250, 120);
        assertTrue(gate.admit(0));
        assertTrue(gate.admit(200));
        assertTrue(gate.admit(250));
        assertFalse(gate.dropping());
        assertEquals(0, gate.dropped());
    }

    @Test
    public void dropsUntilTheQueueDrainsToTheResumeLevel() {
        AudioLatencyGate gate = new AudioLatencyGate(250, 120);
        assertFalse(gate.admit(251));
        assertTrue(gate.dropping());
        assertFalse(gate.admit(200));
        assertFalse(gate.admit(121));
        assertTrue(gate.admit(120));
        assertFalse(gate.dropping());
        assertTrue(gate.admit(240));
        assertEquals(3, gate.dropped());
    }

    @Test
    public void playerLimitsMatchTheSpec() {
        assertEquals(250, AacAudioPlayer.MAX_QUEUED_MS);
        assertTrue(AacAudioPlayer.RESUME_QUEUED_MS < AacAudioPlayer.MAX_QUEUED_MS);
        assertTrue(AacAudioPlayer.PREFILL_MS < AacAudioPlayer.RESUME_QUEUED_MS);
    }

    @Test
    public void convertsFramesToMilliseconds() {
        assertEquals(21, AudioLatencyGate.framesToMs(1024, 48000));
        assertEquals(250, AudioLatencyGate.framesToMs(12000, 48000));
        assertEquals(0, AudioLatencyGate.framesToMs(-5, 48000));
        assertEquals(0, AudioLatencyGate.framesToMs(100, 0));
    }

    @Test(expected = IllegalArgumentException.class)
    public void rejectsResumeAboveMaximum() {
        new AudioLatencyGate(100, 200);
    }

    @Test
    public void micChunksAreTwentyMilliseconds() {
        assertEquals(640, MicCapture.CHUNK_BYTES);
        assertEquals(32000, MicCapture.MAX_RECORD_BYTES);
    }
}
