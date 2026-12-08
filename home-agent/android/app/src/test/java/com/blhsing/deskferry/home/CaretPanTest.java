package com.blhsing.deskferry.home;

import static org.junit.Assert.assertEquals;

import org.junit.Test;

public class CaretPanTest {
    @Test
    public void pansTheLeastToShowTheCaret() {
        // Already visible: no move.
        assertEquals(0f, ScreenViewerActivity.ZoomImageView.panToShow(100, 120, 800, 24), 0f);
        // Below the view (behind the keyboard): up just enough to sit above it with the margin.
        assertEquals(-244f, ScreenViewerActivity.ZoomImageView.panToShow(1000, 1020, 800, 24), 0f);
        // Above the view: down to the margin.
        assertEquals(74f, ScreenViewerActivity.ZoomImageView.panToShow(-50, -30, 800, 24), 0f);
        // Larger than the view: show its start.
        assertEquals(-376f, ScreenViewerActivity.ZoomImageView.panToShow(400, 1400, 800, 24), 0f);
    }

    @Test
    public void labelsDisplays() {
        assertEquals("Display 2 (main) 2560×1440", ScreenViewerActivity.displayLabel("Display 2", true, 2560, 1440));
        assertEquals("Display 1 1920×1080", ScreenViewerActivity.displayLabel("Display 1", false, 1920, 1080));
    }
}
