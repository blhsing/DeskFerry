package com.blhsing.deskferry.home;

import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;

public class HomePrefsTest {
    @Test
    public void viewerZoomKeepsAutoFitAndValidPercentsOnly() {
        assertEquals(0f, HomePrefs.sanitizeViewerZoom(0f), 0f);
        assertEquals(10f, HomePrefs.sanitizeViewerZoom(10f), 0f);
        assertEquals(125.5f, HomePrefs.sanitizeViewerZoom(125.5f), 0f);
        assertEquals(1600f, HomePrefs.sanitizeViewerZoom(1600f), 0f);
        assertEquals(0f, HomePrefs.sanitizeViewerZoom(9.9f), 0f);
        assertEquals(0f, HomePrefs.sanitizeViewerZoom(1600.1f), 0f);
        assertEquals(0f, HomePrefs.sanitizeViewerZoom(Float.NaN), 0f);
        assertEquals("zoom:work pc", HomePrefs.viewerZoomKey(" Work PC "));
        assertEquals("zoom:", HomePrefs.viewerZoomKey(null));
    }

    @Test
    public void selectedTabKeepsKnownTabsOnly() {
        assertEquals(0, HomePrefs.sanitizeSelectedTab(0));
        assertEquals(1, HomePrefs.sanitizeSelectedTab(1));
        assertEquals(2, HomePrefs.sanitizeSelectedTab(2));
        assertEquals(0, HomePrefs.sanitizeSelectedTab(-1));
        assertEquals(0, HomePrefs.sanitizeSelectedTab(3));
    }

    @Test
    public void renamedDestinationMovesEveryViewerSettingKey() {
        assertEquals("viewer_toggle:keyboard:new pc",
                HomePrefs.renamedViewerSettingKey("viewer_toggle:keyboard:old pc", "Old PC", "New PC"));
        assertEquals("audio_quality:new pc",
                HomePrefs.renamedViewerSettingKey("audio_quality:old pc", "Old PC", "New PC"));
        assertEquals("zoom:new pc",
                HomePrefs.renamedViewerSettingKey("zoom:old pc", "Old PC", "New PC"));
        assertEquals("display:new pc",
                HomePrefs.renamedViewerSettingKey("display:old pc", "Old PC", "New PC"));
        assertEquals("min_fps:new pc",
                HomePrefs.renamedViewerSettingKey("min_fps:old pc", "Old PC", "New PC"));
    }

    @Test
    public void renamedDestinationLeavesOtherKeysAlone() {
        assertNull(HomePrefs.renamedViewerSettingKey(null, "Old PC", "New PC"));
        assertNull(HomePrefs.renamedViewerSettingKey("viewer_toggle:keyboard:other", "Old PC", "New PC"));
        assertNull(HomePrefs.renamedViewerSettingKey("display:other", "Old PC", "New PC"));
        assertNull(HomePrefs.renamedViewerSettingKey("selected_tab", "Old PC", "New PC"));
        assertNull(HomePrefs.renamedViewerSettingKey("destinations", "Old PC", "New PC"));
        // The same name twice tests membership, for deleting a destination's settings.
        assertEquals("display:old pc",
                HomePrefs.renamedViewerSettingKey("display:old pc", "Old PC", "Old PC"));
    }
}
