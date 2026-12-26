package com.blhsing.deskferry.home;

import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class ScreenViewerActivityTest {
    @Test
    public void screenReconnectDelayGrowsToThirtySeconds() {
        long[] want = {2_000, 4_000, 8_000, 16_000, 30_000, 30_000};
        for (int attempt = 0; attempt < want.length; attempt++) {
            assertEquals(want[attempt], ScreenViewerActivity.screenReconnectDelayMs(attempt));
        }
    }

    @Test
    public void rejectionCarriesTheWaitTheWorkPcAskedFor() {
        ResumableRelayStream.SessionRejectedException wait = new ResumableRelayStream.SessionRejectedException(
                "service-disabled", "Remote Desktop just closed on the Work PC; retry in 58s");
        assertEquals(58, wait.retryAfterSeconds);
        assertEquals("Remote Desktop just closed on the Work PC", wait.reason);
        ResumableRelayStream.SessionRejectedException refused = new ResumableRelayStream.SessionRejectedException(
                "service-disabled", "local service unavailable");
        assertEquals(0, refused.retryAfterSeconds);
        assertEquals("local service unavailable", refused.reason);
    }

    @Test
    public void rememberedDisplayWaitsUntilSessionIsLive() {
        // The hello arrives before the session is marked live: the remembered
        // display must not be sent (and dropped) then, only once live.
        assertFalse(ScreenViewerActivity.shouldSendDisplay(true, false, "display-1", "all", true));
        assertTrue(ScreenViewerActivity.shouldSendDisplay(true, true, "display-1", "all", true));
        assertFalse(ScreenViewerActivity.shouldSendDisplay(true, true, "all", "all", true));
        assertFalse(ScreenViewerActivity.shouldSendDisplay(true, true, "display-1", "display-1", true));
        assertFalse(ScreenViewerActivity.shouldSendDisplay(true, true, "display-9", "all", false));
        assertFalse(ScreenViewerActivity.shouldSendDisplay(false, true, "display-1", "all", true));
        assertFalse(ScreenViewerActivity.shouldSendDisplay(true, true, "", "all", true));
        assertFalse(ScreenViewerActivity.shouldSendDisplay(true, true, null, "all", true));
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

    @Test
    public void gatherTextSaysHowManyWindowsMoved() {
        assertEquals("Every window is already on Display 1.", ScreenViewerActivity.gatherText(0, 0, "Display 1"));
        assertEquals("Moved 1 window to Display 1.", ScreenViewerActivity.gatherText(1, 0, "Display 1"));
        assertEquals("Moved 4 windows to Display 1; 1 window did not move.", ScreenViewerActivity.gatherText(4, 1, "Display 1"));
        assertEquals("Could not move 2 windows to Display 1.", ScreenViewerActivity.gatherText(0, 2, "Display 1"));
    }
}
