package com.blhsing.deskferry.home;

import android.content.Context;
import android.content.SharedPreferences;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.util.ArrayList;
import java.util.List;

final class HomePrefs {
    static final String PREFS = "deskferry_home";
    static final String PREF_RELAY_URL = "relay_url";
    static final String PREF_LOCAL_PORT = "local_port";
	static final String PREF_LOCAL_SMB_PORT = "local_smb_port";
    static final String PREF_PROXY = "proxy";
    static final String PREF_LOG_RETENTION_DAYS = "log_retention_days";
    static final String PREF_DESTINATIONS = "destinations";
    static final String PREF_SELECTED_DESTINATION = "selected_destination";
    /** The screen viewer syncs the clipboard both ways while in control; on by default. */
    static final String PREF_CLIPBOARD_SYNC = "clipboard_sync";
    static final String PREF_SELECTED_TAB = "selected_tab";
    /** Older screen viewer choices (display and Min fps) live in this file. */
    static final String SCREEN_VIEWER_PREFS = "screen_viewer";
    static final int DEFAULT_LOCAL_PORT = 3389;
	static final int DEFAULT_LOCAL_SMB_PORT = 1445;
    static final int DEFAULT_LOG_RETENTION_DAYS = 7;

    private HomePrefs() {
    }

    static String loadRelayUrl(Context context) {
        return prefs(context).getString(PREF_RELAY_URL, RelayUrls.DEFAULT_RELAY_URL);
    }

    static int loadLocalPort(Context context) {
        return sanitizePort(prefs(context).getInt(PREF_LOCAL_PORT, DEFAULT_LOCAL_PORT));
    }

	static int loadLocalSMBPort(Context context) {
		return sanitizeSMBPort(prefs(context).getInt(PREF_LOCAL_SMB_PORT, DEFAULT_LOCAL_SMB_PORT));
	}

    static String loadProxy(Context context) {
        return prefs(context).getString(PREF_PROXY, ProxySettings.DEFAULT);
    }

    static int loadLogRetentionDays(Context context) {
        return sanitizeLogRetentionDays(prefs(context).getInt(PREF_LOG_RETENTION_DAYS, DEFAULT_LOG_RETENTION_DAYS));
    }

    /** The screen viewer's "Sound quality" for a destination: "adaptive" (default) or a tier name. */
    static String loadAudioQuality(Context context, String destination) {
        return prefs(context).getString(audioQualityKey(destination), AudioQuality.ADAPTIVE);
    }

    static void saveAudioQuality(Context context, String destination, String tier) {
        prefs(context).edit().putString(audioQualityKey(destination), tier).apply();
    }

    static String audioQualityKey(String destination) {
        return "audio_quality:" + destinationKey(destination);
    }

    /** The screen viewer's zoom for a destination, in percent; 0 is Auto Fit. */
    static float loadViewerZoom(Context context, String destination) {
        return sanitizeViewerZoom(prefs(context).getFloat(viewerZoomKey(destination), 0f));
    }

    static void saveViewerZoom(Context context, String destination, float percent) {
        prefs(context).edit().putFloat(viewerZoomKey(destination), sanitizeViewerZoom(percent)).apply();
    }

    static String viewerZoomKey(String destination) {
        return "zoom:" + destinationKey(destination);
    }

    static float sanitizeViewerZoom(float percent) {
        return percent == 0f || (percent >= 10f && percent <= 1600f) ? percent : 0f;
    }

    static int loadSelectedTab(Context context) {
        return sanitizeSelectedTab(prefs(context).getInt(PREF_SELECTED_TAB, 0));
    }

    static void saveSelectedTab(Context context, int tab) {
        prefs(context).edit().putInt(PREF_SELECTED_TAB, sanitizeSelectedTab(tab)).apply();
    }

    static int sanitizeSelectedTab(int tab) {
        return tab >= 0 && tab <= 2 ? tab : 0;
    }

    private static String destinationKey(String destination) {
        return destination == null ? "" : destination.trim().toLowerCase(java.util.Locale.ROOT);
    }

    /** Moves a renamed destination's screen viewer choices to its new name. */
    static void renameDestinationViewerSettings(Context context, String oldName, String newName) {
        if (destinationKey(oldName).equals(destinationKey(newName))) return;
        for (String file : new String[]{PREFS, SCREEN_VIEWER_PREFS}) {
            SharedPreferences preferences = context.getSharedPreferences(file, Context.MODE_PRIVATE);
            SharedPreferences.Editor editor = preferences.edit();
            boolean changed = false;
            for (java.util.Map.Entry<String, ?> entry : preferences.getAll().entrySet()) {
                String renamed = renamedViewerSettingKey(entry.getKey(), oldName, newName);
                if (renamed == null) continue;
                editor.remove(entry.getKey());
                Object value = entry.getValue();
                if (value instanceof Boolean) editor.putBoolean(renamed, (Boolean) value);
                else if (value instanceof String) editor.putString(renamed, (String) value);
                else if (value instanceof Float) editor.putFloat(renamed, (Float) value);
                else if (value instanceof Integer) editor.putInt(renamed, (Integer) value);
                else if (value instanceof Long) editor.putLong(renamed, (Long) value);
                changed = true;
            }
            if (changed) editor.apply();
        }
    }

    /** Forgets a deleted destination's screen viewer choices. */
    static void deleteDestinationViewerSettings(Context context, String name) {
        for (String file : new String[]{PREFS, SCREEN_VIEWER_PREFS}) {
            SharedPreferences preferences = context.getSharedPreferences(file, Context.MODE_PRIVATE);
            SharedPreferences.Editor editor = preferences.edit();
            boolean changed = false;
            for (String key : preferences.getAll().keySet()) {
                if (renamedViewerSettingKey(key, name, name) != null) {
                    editor.remove(key);
                    changed = true;
                }
            }
            if (changed) editor.apply();
        }
    }

    /**
     * The key a per-destination screen viewer choice moves to when its
     * destination is renamed, or null when the key is not such a choice for
     * {@code oldName}. Passing the same name twice tests membership.
     */
    static String renamedViewerSettingKey(String key, String oldName, String newName) {
        if (key == null) return null;
        String oldKey = destinationKey(oldName);
        String newKey = destinationKey(newName);
        String togglePrefix = "viewer_toggle:";
        if (key.startsWith(togglePrefix)) {
            String rest = key.substring(togglePrefix.length());
            int separator = rest.indexOf(':');
            if (separator < 0 || !rest.substring(separator + 1).equals(oldKey)) return null;
            return togglePrefix + rest.substring(0, separator + 1) + newKey;
        }
        for (String prefix : new String[]{"audio_quality:", "zoom:", "display:", "min_fps:"}) {
            if (key.startsWith(prefix)) {
                return key.substring(prefix.length()).equals(oldKey) ? prefix + newKey : null;
            }
        }
        return null;
    }

    /**
     * A screen viewer toggle for a destination ("sound", "clipboard_sync", "control",
     * "microphone", "privacy", "fullscreen", "keyboard", "screenshot_to_clipboard"),
     * as the person last chose it; fallback when they never did.
     */
    static boolean loadViewerToggle(Context context, String destination, String name, boolean fallback) {
        return prefs(context).getBoolean(viewerToggleKey(destination, name), fallback);
    }

    static void saveViewerToggle(Context context, String destination, String name, boolean on) {
        prefs(context).edit().putBoolean(viewerToggleKey(destination, name), on).apply();
    }

    static String viewerToggleKey(String destination, String name) {
        return "viewer_toggle:" + name + ":" + (destination == null ? "" : destination.trim().toLowerCase(java.util.Locale.ROOT));
    }

    static boolean loadClipboardSync(Context context) {
        return prefs(context).getBoolean(PREF_CLIPBOARD_SYNC, true);
    }

    static void saveClipboardSync(Context context, boolean enabled) {
        prefs(context).edit().putBoolean(PREF_CLIPBOARD_SYNC, enabled).apply();
    }

    static void save(Context context, String relayUrl, int port, String proxy) {
        prefs(context)
                .edit()
                .putString(PREF_RELAY_URL, relayUrl)
                .putInt(PREF_LOCAL_PORT, sanitizePort(port))
                .putString(PREF_PROXY, proxy)
                .apply();
    }

    static final class Destination {
        String name;
        String relayBases;
        String room;
        String roomProof;
        /** Live screen pre-shared key (base64url), derived with the room proof; empty when unknown. */

        Destination(String name, String relayUrl) {
            this(name, relayUrl, "");
        }

        Destination(String name, String relayUrl, String roomProof) {
            this.name = sanitizeName(name);
            String legacy = relayUrl == null ? "" : relayUrl.trim();
            this.room = RelayUrls.roomFromRelayUrls(legacy);
            try {
                this.relayBases = RelayUrls.joinRelayUrls(RelayUrls.normalizeRelayBaseUrls(legacy));
            } catch (Exception ignored) {
                this.relayBases = RelayUrls.joinRelayUrls(RelayUrls.DEFAULT_RELAY_BASE_URLS);
            }
            this.roomProof = roomProof == null ? "" : roomProof.trim();
        }

        Destination(String name, String relayBases, String room, String roomProof) {
            this.name = sanitizeName(name);
            this.relayBases = relayBases == null ? "" : relayBases.trim();
            this.room = room == null || room.trim().isEmpty() ? RelayUrls.DEFAULT_ROOM : room.trim();
            this.roomProof = roomProof == null ? "" : roomProof.trim();
        }

        String relayUrl() {
            try {
                return RelayUrls.joinRelayUrls(RelayUrls.relayRoomUrls(RelayUrls.normalizeRelayBaseUrls(relayBases), room));
            } catch (Exception ignored) {
                return RelayUrls.DEFAULT_RELAY_URL;
            }
        }
    }

    static List<Destination> loadDestinations(Context context) {
        ArrayList<Destination> result = new ArrayList<>();
        String encoded = prefs(context).getString(PREF_DESTINATIONS, "");
        if (encoded != null && !encoded.trim().isEmpty()) {
            try {
                JSONArray array = new JSONArray(encoded);
                for (int i = 0; i < array.length(); i++) {
                    JSONObject item = array.getJSONObject(i);
                    String name = sanitizeName(item.optString("name", "Work"));
                    String relayBases = item.optString("relay_bases", "").trim();
                    String room = item.optString("room", "").trim();
                    String relayUrl = item.optString("relay_url", "").trim();
                    if (!relayBases.isEmpty()) {
                        result.add(new Destination(uniqueName(result, name), relayBases, room,
                                item.optString("room_proof", "")));
                    } else if (!relayUrl.isEmpty()) {
                        result.add(new Destination(uniqueName(result, name), relayUrl, item.optString("room_proof", "")));
                    } else {
                        continue;
                    }
                    Destination loaded = result.get(result.size() - 1);
                }
            } catch (JSONException ignored) {
                result.clear();
            }
        }
        if (result.isEmpty()) {
            SharedPreferences preferences = prefs(context);
            if (preferences.contains(PREF_RELAY_URL)) {
                result.add(new Destination("Work", loadRelayUrl(context)));
            } else {
                result.add(new Destination("Work", RelayUrls.joinRelayUrls(RelayUrls.DEFAULT_RELAY_BASE_URLS),
                        RelayUrls.DEFAULT_ROOM, ""));
            }
        }
        return result;
    }

    static int loadSelectedDestination(Context context, int count) {
        int selected = prefs(context).getInt(PREF_SELECTED_DESTINATION, 0);
        return selected >= 0 && selected < count ? selected : 0;
    }

    static void saveDestinations(Context context, List<Destination> destinations, int selected, int port) {
        saveDestinations(context, destinations, selected, port, loadProxy(context));
    }

    static void saveDestinations(Context context, List<Destination> destinations, int selected, int port, String proxy) {
        saveDestinations(context, destinations, selected, port, proxy, loadLogRetentionDays(context));
    }

    static void saveDestinations(Context context, List<Destination> destinations, int selected, int port, String proxy, int logRetentionDays) {
		saveDestinations(context, destinations, selected, port, proxy, logRetentionDays, loadLocalSMBPort(context));
	}

	static void saveDestinations(Context context, List<Destination> destinations, int selected, int port, String proxy, int logRetentionDays, int smbPort) {
        JSONArray array = new JSONArray();
        for (Destination destination : destinations) {
            JSONObject item = new JSONObject();
            try {
                item.put("name", sanitizeName(destination.name));
                item.put("relay_bases", destination.relayBases == null ? "" : destination.relayBases.trim());
                item.put("room", destination.room == null ? RelayUrls.DEFAULT_ROOM : destination.room.trim());
                item.put("room_proof", destination.roomProof == null ? "" : destination.roomProof.trim());
                String proof = destination.roomProof == null ? "" : destination.roomProof.trim();
            } catch (JSONException ignored) {
            }
            array.put(item);
        }
        String selectedRelay = destinations.isEmpty()
                ? RelayUrls.DEFAULT_RELAY_URL
                : destinations.get(Math.max(0, Math.min(selected, destinations.size() - 1))).relayUrl();
        prefs(context).edit()
                .putString(PREF_DESTINATIONS, array.toString())
                .putInt(PREF_SELECTED_DESTINATION, Math.max(0, selected))
                .putString(PREF_RELAY_URL, selectedRelay)
                .putInt(PREF_LOCAL_PORT, sanitizePort(port))
				.putInt(PREF_LOCAL_SMB_PORT, sanitizeSMBPort(smbPort))
                .putString(PREF_PROXY, proxy)
                .putInt(PREF_LOG_RETENTION_DAYS, sanitizeLogRetentionDays(logRetentionDays))
                .apply();
    }

    static String loadSelectedRoomProof(Context context) {
        List<Destination> destinations = loadDestinations(context);
        if (destinations.isEmpty()) {
            return "";
        }
        return destinations.get(loadSelectedDestination(context, destinations.size())).roomProof;
    }

    /** Sets or clears the room credential, the relay room proof; the live screen key derives from it. */
    static void setRoomCredential(Destination destination, String relayUrl, String password) {
        if (password == null || password.isEmpty()) {
            destination.roomProof = "";
            return;
        }
        destination.roomProof = RelayUrls.roomPasswordProof(relayUrl, password);
    }

    private static String sanitizeName(String value) {
        String name = value == null ? "" : value.trim();
        return name.isEmpty() ? "Work" : name;
    }

    private static String uniqueName(List<Destination> destinations, String requested) {
        String base = sanitizeName(requested);
        String candidate = base;
        int suffix = 2;
        while (containsName(destinations, candidate)) {
            candidate = base + " " + suffix++;
        }
        return candidate;
    }

    private static boolean containsName(List<Destination> destinations, String name) {
        for (Destination destination : destinations) {
            if (destination.name.equalsIgnoreCase(name)) {
                return true;
            }
        }
        return false;
    }

    static int sanitizePort(int port) {
        return port > 0 && port < 65536 ? port : DEFAULT_LOCAL_PORT;
    }

	static int sanitizeSMBPort(int port) {
		return port >= 1024 && port < 65536 ? port : DEFAULT_LOCAL_SMB_PORT;
	}

    static int sanitizeLogRetentionDays(int days) {
        return days >= 1 && days <= 3650 ? days : DEFAULT_LOG_RETENTION_DAYS;
    }

    private static SharedPreferences prefs(Context context) {
        return context.getSharedPreferences(PREFS, Context.MODE_PRIVATE);
    }
}
