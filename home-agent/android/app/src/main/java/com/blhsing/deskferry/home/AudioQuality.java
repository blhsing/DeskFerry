package com.blhsing.deskferry.home;

import java.util.ArrayList;
import java.util.List;

/**
 * The viewer's "Sound quality" choice: "adaptive" (the Work PC picks the tier from the
 * connection) or one fixed tier of the adaptive audio ladder, sent as
 * {"cmd":"audio_quality","tier":...}. Kept free of Android APIs for unit tests.
 */
final class AudioQuality {
    static final String ADAPTIVE = "adaptive";
    static final String LOSSLESS = "lossless";
    /** The ladder's tier names, best first, as the Work PC names them. */
    static final String[] TIERS = {LOSSLESS, "AAC 256k", "AAC 192k", "AAC 160k", "AAC 128k", "AAC 96k", "AAC 64k", "AAC 32k mono"};

    private AudioQuality() {
    }

    /** The choices to offer: Adaptive first, then the tiers this device decodes. */
    static List<String> choices(boolean flac) {
        List<String> out = new ArrayList<>();
        out.add(ADAPTIVE);
        for (String tier : TIERS) {
            if (!LOSSLESS.equals(tier) || flac) out.add(tier);
        }
        return out;
    }

    /** A saved choice if it is still offered here, otherwise Adaptive. */
    static String sanitize(String saved, boolean flac) {
        return saved != null && choices(flac).contains(saved) ? saved : ADAPTIVE;
    }

    /** How a choice reads in a list: "Adaptive", "Lossless (FLAC)", "AAC 128k". */
    static String label(String tier) {
        if (ADAPTIVE.equals(tier)) return "Adaptive";
        if (LOSSLESS.equals(tier)) return "Lossless (FLAC)";
        return tier;
    }

    /** The toolbar button's text. */
    static String buttonLabel(String tier) {
        return "Sound: " + label(tier);
    }

    /** Why the Work PC refused a choice, for the status line. */
    static String errorText(String tier, String error) {
        String value = error == null ? "" : error.trim();
        int colon = value.indexOf(':');
        String code = colon < 0 ? value : value.substring(0, colon).trim();
        if ("bad_request".equals(code) || "unknown_command".equals(code)) {
            return "Sound quality: the Work PC does not offer " + label(tier) + "; upgrade its DeskFerry or choose another quality";
        }
        String detail = ScreenViewerActivity.describeError(error);
        return "Sound quality: " + (detail.endsWith(".") ? detail.substring(0, detail.length() - 1) : detail);
    }
}
