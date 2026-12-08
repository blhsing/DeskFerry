package com.blhsing.deskferry.home;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import java.util.Arrays;
import org.junit.Test;

public class AudioQualityTest {
    @Test
    public void offersLosslessOnlyWithAFlacDecoder() {
        assertEquals(Arrays.asList("adaptive", "lossless", "AAC 256k", "AAC 192k", "AAC 160k", "AAC 128k", "AAC 96k",
                "AAC 64k", "AAC 32k mono"), AudioQuality.choices(true));
        assertFalse(AudioQuality.choices(false).contains("lossless"));
        assertEquals(8, AudioQuality.choices(false).size());
        assertEquals("adaptive", AudioQuality.choices(false).get(0));
    }

    @Test
    public void sanitizesSavedChoices() {
        assertEquals("AAC 96k", AudioQuality.sanitize("AAC 96k", false));
        assertEquals("lossless", AudioQuality.sanitize("lossless", true));
        assertEquals("adaptive", AudioQuality.sanitize("lossless", false));
        assertEquals("adaptive", AudioQuality.sanitize("AAC 999k", true));
        assertEquals("adaptive", AudioQuality.sanitize(null, true));
    }

    @Test
    public void labelsAndErrors() {
        assertEquals("Sound: Adaptive", AudioQuality.buttonLabel("adaptive"));
        assertEquals("Sound: Lossless (FLAC)", AudioQuality.buttonLabel("lossless"));
        assertEquals("Sound: AAC 32k mono", AudioQuality.buttonLabel("AAC 32k mono"));
        assertTrue(AudioQuality.errorText("lossless", "bad_request: unknown audio tier")
                .startsWith("Sound quality: the Work PC does not offer Lossless (FLAC)"));
        assertEquals("Sound quality: The Work PC did not answer in time", AudioQuality.errorText("AAC 128k", "timeout"));
    }

    @Test
    public void preferenceKeyIsPerDestination() {
        assertEquals("audio_quality:work pc", HomePrefs.audioQualityKey(" Work PC "));
        assertEquals("audio_quality:", HomePrefs.audioQualityKey(null));
    }
}
