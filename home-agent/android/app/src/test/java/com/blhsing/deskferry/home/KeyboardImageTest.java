package com.blhsing.deskferry.home;

import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import java.util.Arrays;
import org.junit.Test;

public class KeyboardImageTest {
    @Test
    public void acceptsImagesFromKeyboards() {
        assertTrue(Arrays.asList(ScreenViewerActivity.KEYBOARD_IMAGE_TYPES).containsAll(Arrays.asList("image/png", "image/jpeg", "image/gif", "image/webp")));
        assertTrue(ScreenViewerActivity.isKeyboardImage("image/PNG"));
        assertTrue(ScreenViewerActivity.isKeyboardImage("image/webp"));
        assertFalse(ScreenViewerActivity.isKeyboardImage("text/plain"));
        assertFalse(ScreenViewerActivity.isKeyboardImage(null));
    }
}
