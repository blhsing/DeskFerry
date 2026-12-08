package com.blhsing.deskferry.home;

import org.junit.Test;

import static org.junit.Assert.assertEquals;

public class ScreenViewerActivityTest {
    @Test
    public void screenReconnectDelayGrowsToThirtySeconds() {
        long[] want = {2_000, 4_000, 8_000, 16_000, 30_000, 30_000};
        for (int attempt = 0; attempt < want.length; attempt++) {
            assertEquals(want[attempt], ScreenViewerActivity.screenReconnectDelayMs(attempt));
        }
    }

    @Test
    public void endedReasonsExplainWhoStoppedTheSession() {
        assertEquals("the person at the Work PC stopped sharing the screen",
                ScreenViewerActivity.endedText("stopped_at_work_pc"));
        assertEquals("the Work PC ended the screen session (shutting_down)",
                ScreenViewerActivity.endedText("shutting_down"));
    }

    @Test
    public void micErrorsExplainWhatToDo() {
        assertEquals("take control before sending your microphone",
                ScreenViewerActivity.micErrorText("control_not_enabled: take control before sending your microphone"));
        assertEquals("the Work PC has no remote microphone; install VB-CABLE in DeskFerry Work Services",
                ScreenViewerActivity.micErrorText("unsupported: this Work PC has no remote microphone"));
        assertEquals("the Work PC's remote microphone is not available: device busy",
                ScreenViewerActivity.micErrorText("failed: the Work PC's remote microphone is not available: device busy"));
        assertEquals("the Work PC did not answer in time.", ScreenViewerActivity.micErrorText("timeout"));
        assertEquals("the Work PC rejected the request.", ScreenViewerActivity.micErrorText(""));
    }
}
