package com.blhsing.deskferry.home;

import android.Manifest;
import android.app.Activity;
import android.content.ClipData;
import android.content.ClipDescription;
import android.content.ClipboardManager;
import android.content.ContentValues;
import android.content.Context;
import android.content.pm.PackageManager;
import android.content.res.ColorStateList;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Canvas;
import android.graphics.Color;
import android.graphics.Matrix;
import android.graphics.Paint;
import android.graphics.PorterDuff;
import android.graphics.PorterDuffXfermode;
import android.graphics.Rect;
import android.graphics.drawable.Drawable;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import android.os.SystemClock;
import android.provider.MediaStore;
import android.provider.Settings;
import android.text.Html;
import android.text.InputType;
import android.text.TextUtils;
import android.util.Log;
import android.view.Gravity;
import android.view.HapticFeedbackConstants;
import android.view.KeyEvent;
import android.view.MenuItem;
import android.view.MotionEvent;
import android.view.ScaleGestureDetector;
import android.view.View;
import android.view.ViewConfiguration;
import android.view.ViewGroup;
import android.view.Window;
import android.view.WindowManager;
import android.view.inputmethod.BaseInputConnection;
import android.view.inputmethod.EditorInfo;
import android.view.inputmethod.InputConnection;
import android.view.inputmethod.InputMethodManager;
import android.widget.AdapterView;
import android.widget.Button;
import android.widget.EditText;
import android.widget.FrameLayout;
import android.widget.HorizontalScrollView;
import android.widget.ImageButton;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.PopupMenu;
import android.widget.Spinner;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.DataInputStream;
import java.io.EOFException;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.InterruptedIOException;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.Callable;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.Semaphore;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;

import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.WebSocket;
import okhttp3.WebSocketListener;
import okio.Buffer;
import okio.ByteString;

/**
 * VNC-like viewer for the Work PC's screen. With a stored screen key it runs the live screen
 * protocol (docs/screen-live-protocol.md) over the relay {@code screen} service and offers remote
 * control; otherwise, or when an older Work agent answers with the legacy stream, it shows a
 * read-only view.
 */
public class ScreenViewerActivity extends Activity {
    private static final String LOG_TAG = "DeskFerryScreen";
    private static final long PING_INTERVAL_MS = 10_000;
    private static final int LEGACY_INTERVAL_MS = 1000;
    private static final int MAX_PENDING_FRAMES = 2;
    private static final long KEYFRAME_REQUEST_INTERVAL_MS = 2000;
    static final String EXTRA_RELAY_URLS = "relay_urls";
    static final String EXTRA_PROXY = "proxy";
    static final String EXTRA_ROOM_PROOF = "room_proof";
    static final String EXTRA_SCREEN_KEY = "screen_key";
    static final String EXTRA_DESTINATION = "destination";

    static final String PASSWORD_MISMATCH_MESSAGE =
            "Room password mismatch — re-enter the room password for this destination";

    // Windows virtual-key codes.
    static final int VK_BACK = 0x08;
    static final int VK_TAB = 0x09;
    static final int VK_RETURN = 0x0D;
    static final int VK_CONTROL = 0x11;
    static final int VK_MENU = 0x12;
    static final int VK_ESCAPE = 0x1B;
    static final int VK_PRIOR = 0x21;
    static final int VK_NEXT = 0x22;
    static final int VK_END = 0x23;
    static final int VK_HOME = 0x24;
    static final int VK_LEFT = 0x25;
    static final int VK_UP = 0x26;
    static final int VK_RIGHT = 0x27;
    static final int VK_DOWN = 0x28;
    static final int VK_INSERT = 0x2D;
    static final int VK_DELETE = 0x2E;
    static final int VK_LWIN = 0x5B;
    static final int VK_F1 = 0x70;

    private static final int REQUEST_WRITE_IMAGES = 2001;
    private static final int REQUEST_RECORD_AUDIO = 2002;
    /** How long an audio or microphone notice stays on the status line. */
    private static final long AUDIO_NOTICE_MS = 8000;
    /** A progress notice stays this long unless the next update replaces it. */
    private static final long CLIPBOARD_PROGRESS_NOTICE_MS = 2500;
    /** Cache folder for Android content whose size its app does not report, while it is sent. */
    static final String CLIPBOARD_SEND_DIR = "clipboard-send";
    /** A lone PNG up to this size also goes as an image/png item, so it pastes as a picture. */
    static final long CLIPBOARD_IMAGE_ITEM_MAX = 32L << 20;
    private final Handler mainHandler = new Handler(Looper.getMainLooper());
    private final Map<Long, ReplyHandler> pendingReplies = new ConcurrentHashMap<>();
    private final AtomicLong nextCommandId = new AtomicLong();
    private final Paint srcPaint = new Paint();
    private final Paint scaledPaint = new Paint(Paint.FILTER_BITMAP_FLAG);
    private final Paint fillPaint = new Paint();
    private ExecutorService decoders;
    /** Set while the activity is stopped: video streams release their codec and are skipped. */
    private volatile boolean videoSuspended;
    private ZoomImageView imageView;
    private TextView status;
    private Spinner zoomPreset;
    private EditText zoomInput;
    private TextView zoomValue;
    private Ui ui;
    private TextView statusChip;
    private TextView emptyView;
    private ImageButton fullscreenButton;
    private Button liveButton;
    private ImageButton controlButton;
    private ImageButton keyboardButton;
    private ImageButton cadButton;
    private ImageButton clipboardButton;
    private ImageButton soundButton;
    private ImageButton micButton;
    /** Turns the Work PC's privacy screen on and off. */
    private ImageButton privacyButton;
    private android.widget.Button minFpsButton;
    private android.widget.Button soundQualityButton;
    /** Display: every monitor of the Work PC (the default) or one; hidden with one monitor. */
    private android.widget.Button displayButton;
    /** The remembered display still to share once the session is live and lists it. */
    private String pendingDisplay;
    private float pendingZoomPercent;
    private boolean zoomSavePending;
    private final Runnable saveZoomTask = this::savePendingZoom;
    private JSONArray displays = new JSONArray();
    private String sharedDisplay = "all";
    private boolean displaysCapable;
    /** Moves the windows on the Work PC's other monitors to the one shown. */
    private ImageButton gatherButton;
    private boolean gatherCapable;
    private boolean gatherPending;
    /** The Work PC can say where the text cursor is: the view follows it while typing. */
    private boolean caretCapable;
    private final Runnable caretFollow = this::requestCaretPan;
    /** The "Sound quality" choice for this destination: "adaptive" or a tier name. */
    private String audioQuality = AudioQuality.ADAPTIVE;
    /** Frame rate below which the Work PC compresses changing areas; 0 asks for lossless only. */
    private int minFps = 30;
    static final int DEFAULT_MIN_FPS = 30;
    static final int MAX_MIN_FPS = 120;
    private HorizontalScrollView extraKeysScroll;
    private Button ctrlKey;
    private Button altKey;
    private Button winKey;
    private KeyCaptureView keyCapture;
    private OkHttpClient client;
    /** The relay stream of the current session; it resumes over new transports by itself. */
    private volatile ResumableRelayStream stream;
    private volatile Session session;
    private Bitmap current;
    private Canvas currentCanvas;
    private List<String> relayUrls;
    private String proxy;
    private String roomProof;
    private String screenKey;
    private String deviceName;
    private volatile boolean paired;
    private volatile boolean closing;
    private volatile int generation;
    private int recoveryAttempts;
    private boolean fullscreen;
    private boolean updatingZoomControls;

    // Session state, main thread only.
    private boolean running;
    private Phase phase = Phase.IDLE;
    private boolean controlAllowed;
    private boolean controlActive;
    private boolean locked;
    private String desktop = "";
    /** The Work PC's audio quality tier from status messages, such as "AAC 128k" or "lossless". */
    private String audioTier = "";
    private int viewers;
    private boolean keyboardMode;
    private boolean stickyCtrl;
    private boolean stickyAlt;
    private boolean stickyWin;
    private String finalError;
    // Audio state, main thread only.
    /** The user's Sound toggle; on by default. */
    private boolean soundOn = true;
    /** The live session plays audio: this viewer asked for it and the Work PC streams sound. */
    private boolean audioCapable;
    /** The Work PC has a virtual microphone. */
    private boolean micCapable;
    /** The Work PC offers a privacy screen; it is on; a change is on its way. */
    private boolean privacyCapable;
    private boolean privacyOn;
    private boolean privacyPending;
    /** The Work PC accepted the microphone and this device is capturing. */
    private boolean micActive;
    /** A mic request awaits the Work PC's reply. */
    private boolean micPending;
    /** Bumped whenever the microphone stops, so a late reply cannot start it again. */
    private int micRequest;
    private MicCapture micCapture;
    private String audioNotice;
    private long audioNoticeUntil;
    // Clipboard sync, main thread only unless noted.
    /** The Work PC offers the clipboard channel for this session. */
    private boolean clipboardCapable;
    /** The user's "Sync clipboard" setting; on by default. */
    private boolean clipboardSyncOn = true;
    /** Copy of clipboardSyncOn for the clipboard thread. */
    private volatile boolean clipboardSyncWanted = true;
    private ClipboardLink clipboardLink;
    private boolean clipboardChannelOpen;
    private String clipboardNotice;
    private long clipboardNoticeUntil;
    /** The Android clipboard last set, sent or seen as a baseline; equal copies are not sent. */
    private String lastClipDigest;
    /** Bumped for each Android copy to send; a copy in flight stops when it moves on. Any thread. */
    private final AtomicLong outgoingTicket = new AtomicLong();
    /** Reads and sends Android copies, one at a time. */
    private ExecutorService clipboardSender;
    private final ClipboardManager.OnPrimaryClipChangedListener clipListener = this::checkAndroidClipboard;
    private final HashMap<Long, Bitmap> cursorShapes = new HashMap<>();
    // Statistics, main thread only.
    private long statWindowStart;
    private int statFrames;
    private long statReceivedStart;
    private double fps;
    private double kbps;
    // Pointer state, main thread only.
    private long lastTapAt;
    private float lastTapViewX;
    private float lastTapViewY;
    private int[] lastTapPoint;
    private float scrollRemainderX;
    private float scrollRemainderY;

    private enum Phase { IDLE, CONNECTING, LIVE, LEGACY, STOPPED, ERROR }

    interface ReplyHandler {
        void onReply(boolean ok, JSONObject result, String error);
    }

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        setTheme(R.style.ViewerTheme);
        requestWindowFeature(Window.FEATURE_NO_TITLE);
        getWindow().setSoftInputMode(WindowManager.LayoutParams.SOFT_INPUT_ADJUST_RESIZE
                | WindowManager.LayoutParams.SOFT_INPUT_STATE_HIDDEN);
        srcPaint.setXfermode(new PorterDuffXfermode(PorterDuff.Mode.SRC));
        scaledPaint.setXfermode(new PorterDuffXfermode(PorterDuff.Mode.SRC));
        fillPaint.setStyle(Paint.Style.FILL);
        fillPaint.setXfermode(new PorterDuffXfermode(PorterDuff.Mode.SRC));
        decoders = Executors.newFixedThreadPool(Math.max(1, Math.min(4, Runtime.getRuntime().availableProcessors())));
        deviceName = deviceName();
        // Sync clipboard falls back to the setting earlier versions kept for every destination.
        clipboardSyncOn = HomePrefs.loadViewerToggle(this, destinationName(), TOGGLE_CLIPBOARD_SYNC, HomePrefs.loadClipboardSync(this));
        soundOn = HomePrefs.loadViewerToggle(this, destinationName(), TOGGLE_SOUND, true);
        clipboardSyncWanted = clipboardSyncOn;
        clipboardSender = Executors.newSingleThreadExecutor();
        deleteStaleClipboardCopies();
        buildUi();
        if (HomePrefs.loadViewerToggle(this, destinationName(), TOGGLE_FULLSCREEN, false)) setFullscreen(true);
        try {
            relayUrls = RelayUrls.normalizeRelayUrls(getIntent().getStringExtra(EXTRA_RELAY_URLS), false);
            proxy = ProxySettings.normalize(getIntent().getStringExtra(EXTRA_PROXY));
            roomProof = empty(getIntent().getStringExtra(EXTRA_ROOM_PROOF));
            screenKey = empty(getIntent().getStringExtra(EXTRA_SCREEN_KEY));
            if (!screenKey.isEmpty() && ScreenKeys.decodeScreenKey(screenKey) == null) screenKey = "";
            OkHttpClient.Builder builder = new OkHttpClient.Builder()
                    .connectTimeout(15, TimeUnit.SECONDS)
                    .readTimeout(0, TimeUnit.MILLISECONDS)
                    .pingInterval(20, TimeUnit.SECONDS);
            ProxySettings.apply(builder, proxy);
            client = builder.build();
            if (relayUrls.isEmpty() || roomProof.isEmpty()) {
                throw new IllegalArgumentException("Relay URLs and a saved room password are required.");
            }
            startLive();
        } catch (Exception ex) {
            showStatus(ex.getMessage(), Ui.Tone.DANGER, "Error");
        }
    }

    @Override
    protected void onPause() {
        if (zoomSavePending) {
            mainHandler.removeCallbacks(saveZoomTask);
            savePendingZoom();
        }
        releaseAllInput();
        super.onPause();
    }

    @Override
    protected void onStart() {
        super.onStart();
        videoSuspended = false;
        ClipboardManager clipboardManager = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
        if (clipboardManager != null) clipboardManager.addPrimaryClipChangedListener(clipListener);
        Session value = session;
        // Video streams were dropped while stopped; ask for a keyframe so the area is current.
        if (value != null && value.videoDroppedWhileSuspended) {
            value.videoDroppedWhileSuspended = false;
            value.requestKeyframe();
        }
        // Sound pauses while the viewer is out of sight; bring it back.
        if (value != null && value.live && audioCapable && soundOn) {
            value.startAudio();
            sendAudioCommand(true);
        }
    }

    @Override
    protected void onStop() {
        releaseAllInput();
        ClipboardManager clipboardManager = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
        if (clipboardManager != null) clipboardManager.removePrimaryClipChangedListener(clipListener);
        // The session thread releases its H.264 codec and skips video until the activity returns.
        videoSuspended = true;
        // Nobody is looking: stop the microphone, release the audio output and ask the Work PC
        // to stop sending sound until the viewer returns.
        stopMic(true);
        Session value = session;
        if (value != null && value.live && audioCapable && soundOn) {
            sendAudioCommand(false);
            value.stopAudio();
        }
        super.onStop();
    }

    @Override
    protected void onDestroy() {
        closing = true;
        stopLive(false);
        mainHandler.removeCallbacksAndMessages(null);
        if (client != null) client.dispatcher().executorService().shutdown();
        if (decoders != null) decoders.shutdownNow();
        if (clipboardSender != null) clipboardSender.shutdownNow();
        super.onDestroy();
    }

    @Override
    public void onWindowFocusChanged(boolean hasFocus) {
        super.onWindowFocusChanged(hasFocus);
        // Android lets only the focused app read the clipboard; a copy made in another app is
        // seen when the viewer is back in front.
        if (hasFocus) checkAndroidClipboard();
    }

    // ---- UI -----------------------------------------------------------------------------

    private void buildUi() {
        ui = Ui.darkTheme(this);
        LinearLayout root = ui.vertical();
        root.setBackgroundColor(ui.surface);

        LinearLayout bar = ui.vertical();
        bar.setBackgroundColor(ui.surface);
        bar.setPadding(dp(12), dp(10), dp(12), dp(10));
        root.addView(bar, new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));

        LinearLayout header = ui.horizontal();
        LinearLayout titles = ui.vertical();
        TextView title = ui.text("Screen viewer", Ui.Type.TITLE);
        title.setSingleLine(true);
        title.setEllipsize(TextUtils.TruncateAt.END);
        titles.addView(title);
        String destination = empty(getIntent().getStringExtra(EXTRA_DESTINATION));
        TextView version = ui.text((destination.isEmpty() ? "" : destination + " · ") + "v" + BuildConfig.VERSION_NAME, Ui.Type.CAPTION);
        version.setSingleLine(true);
        version.setEllipsize(TextUtils.TruncateAt.END);
        titles.addView(version);
        header.addView(titles, ui.weighted(ViewGroup.LayoutParams.WRAP_CONTENT, 1f, 0));
        statusChip = ui.chip(Ui.Tone.NEUTRAL, "Ready");
        header.addView(statusChip, ui.fixed(-1, -1, 8));
        fullscreenButton = ui.iconButton(R.drawable.ic_df_fullscreen, "Full screen", false);
        fullscreenButton.setOnClickListener(v -> toggleFullscreen());
        header.addView(fullscreenButton, ui.fixed(40, 40, 4));
        // The camera takes a screenshot where the arrow beside it last chose: the clipboard
        // or a PNG file in Pictures/DeskFerry, remembered per destination.
        cameraButton = ui.iconButton(R.drawable.ic_df_save, "Save screenshot as PNG", false);
        cameraButton.setOnClickListener(v -> takeScreenshot());
        header.addView(cameraButton, ui.fixed(40, 40, 0));
        ImageButton cameraMenu = ui.iconButton(R.drawable.ic_df_chevron_down, "Where screenshots go", false);
        cameraMenu.setOnClickListener(this::showScreenshotMenu);
        header.addView(cameraMenu, ui.fixed(24, 40, 0));
        showScreenshotChoice();
        bar.addView(header, ui.matchWrap(10));

        LinearLayout controls = ui.horizontal();
        liveButton = ui.primaryButton("Stop live", R.drawable.ic_df_stop);
        liveButton.setOnClickListener(v -> {
            if (running) stopLive(true); else startLive();
        });
        controls.addView(liveButton, ui.weighted(dp(44), 1f, 0));
        controlButton = ui.iconButton(R.drawable.ic_df_control, "Take control", true);
        controlButton.setOnClickListener(v -> toggleControl());
        controls.addView(controlButton, ui.fixed(44, 44, 8));
        keyboardButton = ui.iconButton(R.drawable.ic_df_keyboard, "Keyboard", true);
        keyboardButton.setOnClickListener(v -> toggleKeyboard());
        controls.addView(keyboardButton, ui.fixed(44, 44, 6));
        cadButton = ui.iconButton(R.drawable.ic_df_cad, "Send Ctrl+Alt+Del", true);
        cadButton.setOnClickListener(v -> sendSecureAttention());
        controls.addView(cadButton, ui.fixed(44, 44, 6));
        clipboardButton = ui.iconButton(R.drawable.ic_df_clipboard, "Clipboard", true);
        clipboardButton.setOnClickListener(this::showClipboardMenu);
        controls.addView(clipboardButton, ui.fixed(44, 44, 6));
        soundButton = ui.iconButton(R.drawable.ic_df_sound, "Sound", true);
        soundButton.setOnClickListener(v -> toggleSound());
        soundButton.setOnLongClickListener(v -> {
            showSoundQualityChooser();
            return true;
        });
        controls.addView(soundButton, ui.fixed(44, 44, 6));
        micButton = ui.iconButton(R.drawable.ic_df_mic_off, "Microphone", true);
        micButton.setOnClickListener(v -> toggleMic());
        controls.addView(micButton, ui.fixed(44, 44, 6));
        privacyButton = ui.iconButton(R.drawable.ic_df_privacy_off, "Privacy screen", true);
        privacyButton.setOnClickListener(v -> togglePrivacy());
        controls.addView(privacyButton, ui.fixed(44, 44, 6));
        minFps = loadMinFps();
        minFpsButton = ui.quietButton(minFpsLabel(minFps), 0);
        minFpsButton.setContentDescription("Minimum frames per second");
        minFpsButton.setOnClickListener(v -> showMinFpsChooser());
        controls.addView(minFpsButton, ui.fixed(-1, 44, 6));
        audioQuality = AudioQuality.sanitize(HomePrefs.loadAudioQuality(this, destinationName()),
                AdaptiveAudioPlayer.flacAvailable());
        soundQualityButton = ui.quietButton(AudioQuality.buttonLabel(audioQuality), 0);
        soundQualityButton.setContentDescription("Sound quality");
        soundQualityButton.setOnClickListener(v -> showSoundQualityChooser());
        controls.addView(soundQualityButton, ui.fixed(-1, 44, 6));
        displayButton = ui.quietButton("All monitors", 0);
        displayButton.setContentDescription("Display");
        displayButton.setOnClickListener(v -> showDisplayChooser());
        displayButton.setVisibility(View.GONE);
        controls.addView(displayButton, ui.fixed(-1, 44, 6));
        gatherButton = ui.iconButton(R.drawable.ic_df_gather, "Gather windows", true);
        gatherButton.setOnClickListener(v -> gatherWindows());
        gatherButton.setVisibility(View.GONE);
        controls.addView(gatherButton, ui.fixed(44, 44, 6));
        // On narrow phones the row scrolls instead of squeezing the buttons; when it fits, the
        // live button takes the spare width.
        HorizontalScrollView controlsScroll = new HorizontalScrollView(this);
        controlsScroll.setHorizontalScrollBarEnabled(false);
        controlsScroll.setFillViewport(true);
        controlsScroll.addView(controls, new HorizontalScrollView.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        bar.addView(controlsScroll, ui.matchWrap(8));

        LinearLayout zoomControls = ui.horizontal();
        zoomPreset = ui.spinner();
        zoomPreset.setContentDescription("Zoom preset");
        zoomPreset.setPadding(dp(10), 0, dp(30), 0);
        zoomPreset.setAdapter(ui.spinnerAdapter(java.util.Arrays.asList(
                "Auto Fit", "50%", "75%", "100%", "125%", "150%", "200%", "300%", "400%", "Custom")));
        zoomPreset.setSelection(0);
        zoomPreset.setOnItemSelectedListener(new AdapterView.OnItemSelectedListener() {
            @Override public void onItemSelected(AdapterView<?> parent, View view, int position, long id) {
                if (updatingZoomControls || imageView == null || position == 9) return;
                float[] values = new float[]{0, 50, 75, 100, 125, 150, 200, 300, 400};
                if (position == 0) imageView.setAutoFit(); else imageView.setZoomPercent(values[position]);
                mainHandler.removeCallbacks(saveZoomTask);
                zoomSavePending = false;
                HomePrefs.saveViewerZoom(ScreenViewerActivity.this, destinationName(), values[position]);
            }
            @Override public void onNothingSelected(AdapterView<?> parent) { }
        });
        zoomControls.addView(zoomPreset, ui.fixed(112, 40, 0));
        zoomInput = ui.field("10-1600%");
        zoomInput.setContentDescription("Custom zoom percent");
        zoomInput.setInputType(InputType.TYPE_CLASS_NUMBER | InputType.TYPE_NUMBER_FLAG_DECIMAL);
        zoomInput.setImeOptions(EditorInfo.IME_ACTION_DONE);
        zoomInput.setOnEditorActionListener((view, action, event) -> {
            if (action == EditorInfo.IME_ACTION_DONE) {
                applyCustomZoom();
                return true;
            }
            return false;
        });
        zoomControls.addView(zoomInput, ui.weighted(dp(40), 1f, 8));
        Button apply = ui.quietButton("Apply", 0);
        apply.setPadding(dp(10), 0, dp(10), 0);
        apply.setOnClickListener(v -> applyCustomZoom());
        zoomControls.addView(apply, ui.fixed(-1, 40, 4));
        zoomValue = ui.text("Auto Fit", Ui.Type.CAPTION);
        zoomValue.setTextColor(ui.textSecondary);
        zoomValue.setSingleLine(true);
        zoomValue.setGravity(Gravity.END | Gravity.CENTER_VERTICAL);
        zoomValue.setMinWidth(dp(52));
        zoomControls.addView(zoomValue, ui.fixed(-1, -1, 4));
        bar.addView(zoomControls, ui.matchWrap(0));

        root.addView(ui.divider(), new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, Math.max(1, dp(1))));

        status = ui.text("Ready", Ui.Type.BODY);
        status.setTextSize(13);
        status.setTextColor(ui.textSecondary);
        status.setMaxLines(2);
        status.setEllipsize(TextUtils.TruncateAt.END);
        status.setPadding(dp(14), dp(8), dp(14), dp(8));
        status.setBackgroundColor(ui.bg);
        root.addView(status, new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));

        FrameLayout stage = new FrameLayout(this);
        stage.setBackgroundColor(Color.BLACK);
        keyCapture = new KeyCaptureView(this);
        stage.addView(keyCapture, new FrameLayout.LayoutParams(1, 1));
        imageView = new ZoomImageView(this);
        imageView.setZoomListener(this::showZoomValue);
        // The keyboard shrinks the view (adjustResize): keep the text cursor in sight.
        imageView.addOnLayoutChangeListener((view, left, top, right, bottom, oldLeft, oldTop, oldRight, oldBottom) -> {
            if (keyboardMode && bottom - top != oldBottom - oldTop) followCaretSoon(150);
        });
        imageView.setRemoteInput(new PointerInput());
        imageView.setBackgroundColor(Color.BLACK);
        stage.addView(imageView, new FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        emptyView = ui.text("No screen yet. The Work PC's screen appears here once the live view connects.", Ui.Type.BODY);
        emptyView.setTextColor(ui.textMuted);
        emptyView.setGravity(Gravity.CENTER);
        emptyView.setPadding(dp(32), 0, dp(32), 0);
        stage.addView(emptyView, new FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT, Gravity.CENTER));
        root.addView(stage, new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));

        extraKeysScroll = new HorizontalScrollView(this);
        extraKeysScroll.setHorizontalScrollBarEnabled(false);
        extraKeysScroll.setBackgroundColor(ui.surface);
        LinearLayout keys = ui.horizontal();
        keys.setPadding(dp(8), dp(6), dp(8), dp(6));
        addExtraKey(keys, "Esc", v -> sendKey(VK_ESCAPE, false));
        addExtraKey(keys, "Tab", v -> sendKey(VK_TAB, false));
        ctrlKey = addExtraKey(keys, "Ctrl", v -> { stickyCtrl = !stickyCtrl; updateModifierKeys(); });
        altKey = addExtraKey(keys, "Alt", v -> { stickyAlt = !stickyAlt; updateModifierKeys(); });
        winKey = addExtraKey(keys, "Win", v -> { stickyWin = !stickyWin; updateModifierKeys(); });
        addExtraKey(keys, "←", v -> sendKey(VK_LEFT, true));
        addExtraKey(keys, "↑", v -> sendKey(VK_UP, true));
        addExtraKey(keys, "↓", v -> sendKey(VK_DOWN, true));
        addExtraKey(keys, "→", v -> sendKey(VK_RIGHT, true));
        addExtraKey(keys, "Del", v -> sendKey(VK_DELETE, true));
        extraKeysScroll.addView(keys, new HorizontalScrollView.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        extraKeysScroll.setVisibility(View.GONE);
        root.addView(extraKeysScroll, new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        restoreZoom();

        // The window decor (and its insets controller) exists only after setContentView.
        setContentView(root);
        ui.applySystemBars(this, root, ui.surface);
        updateControls();
    }

    private Button addExtraKey(LinearLayout parent, String label, View.OnClickListener listener) {
        Button button = ui.secondaryButton(label, 0);
        button.setTextSize(13);
        button.setPadding(dp(12), 0, dp(12), 0);
        button.setMinWidth(dp(48));
        button.setOnClickListener(listener);
        parent.addView(button, ui.fixed(-1, 40, parent.getChildCount() == 0 ? 0 : 6));
        return button;
    }

    private void updateModifierKeys() {
        styleToggle(ctrlKey, stickyCtrl);
        styleToggle(altKey, stickyAlt);
        styleToggle(winKey, stickyWin);
    }

    private void styleToggle(Button button, boolean on) {
        if (button == null) return;
        if (on) ui.stylePrimary(button); else ui.styleSecondary(button);
    }

    /** Main thread: reflects session phase and control state on the toolbar. */
    private void updateControls() {
        if (liveButton == null) return;
        liveButton.setText(running ? "Stop live" : "Start live");
        ui.setButtonIcon(liveButton, running ? R.drawable.ic_df_stop : R.drawable.ic_df_live);
        if (running) ui.styleSecondary(liveButton); else ui.stylePrimary(liveButton);
        boolean canControl = phase == Phase.LIVE && controlAllowed;
        controlButton.setAlpha(canControl ? 1f : 0.45f);
        String controlLabel = controlActive ? "Stop control" : "Take control";
        controlButton.setContentDescription(canControl ? controlLabel : controlLabel + " (" + controlUnavailableReason() + ")");
        if (Build.VERSION.SDK_INT >= 26) controlButton.setTooltipText(controlButton.getContentDescription());
        if (controlActive) {
            controlButton.setBackground(ui.shape(ui.primarySoft, ui.primary, 8));
            controlButton.setImageTintList(ColorStateList.valueOf(ui.primary));
        } else {
            controlButton.setBackground(ui.shape(ui.surface, ui.borderStrong, 8));
            controlButton.setImageTintList(ColorStateList.valueOf(ui.textSecondary));
        }
        float controlAlpha = controlActive ? 1f : 0.45f;
        keyboardButton.setAlpha(controlAlpha);
        cadButton.setAlpha(controlAlpha);
        clipboardButton.setAlpha(phase == Phase.LIVE && clipboardCapable && controlActive ? 1f : 0.45f);
        describeButton(clipboardButton, !clipboardCapable || phase != Phase.LIVE ? "Clipboard sync (unavailable)"
                : !clipboardSyncOn ? "Clipboard sync (off)"
                : clipboardChannelOpen ? "Clipboard sync (on while you are in control)" : "Clipboard sync (connecting)");
        if (keyboardMode) {
            keyboardButton.setBackground(ui.shape(ui.primarySoft, ui.primary, 8));
            keyboardButton.setImageTintList(ColorStateList.valueOf(ui.primary));
        } else {
            keyboardButton.setBackground(ui.shape(ui.surface, ui.borderStrong, 8));
            keyboardButton.setImageTintList(ColorStateList.valueOf(ui.textSecondary));
        }
        boolean canSound = phase == Phase.LIVE && audioCapable;
        if (soundQualityButton != null) soundQualityButton.setAlpha(canSound ? 1f : 0.45f);
        boolean soundPlaying = canSound && soundOn;
        soundButton.setImageResource(soundPlaying ? R.drawable.ic_df_sound : R.drawable.ic_df_sound_off);
        styleIconToggle(soundButton, soundPlaying, canSound);
        String soundLabel = soundOn ? "Turn sound off" : "Turn sound on";
        describeButton(soundButton, canSound ? soundLabel : soundLabel + " (" + soundUnavailableReason() + ")");
        boolean canMic = phase == Phase.LIVE && controlActive && micCapable;
        boolean micOn = micActive || micPending;
        micButton.setImageResource(micOn ? R.drawable.ic_df_mic : R.drawable.ic_df_mic_off);
        styleIconToggle(micButton, micOn, canMic || micOn);
        String micLabel = micOn ? "Stop microphone" : "Send microphone";
        describeButton(micButton, canMic || micOn ? micLabel : micLabel + " (" + micUnavailableReason() + ")");
        if (gatherButton != null) {
            String reason = gatherUnavailableReason();
            styleIconToggle(gatherButton, false, reason == null);
            describeButton(gatherButton, reason == null ? "Gather windows: move the windows on the Work PC's other monitors to the one you are viewing"
                    : "Gather windows (" + reason + ")");
        }
        boolean canPrivacy = phase == Phase.LIVE && privacyCapable && controlAllowed && !privacyPending;
        privacyButton.setImageResource(privacyOn ? R.drawable.ic_df_privacy : R.drawable.ic_df_privacy_off);
        styleIconToggle(privacyButton, privacyOn, canPrivacy);
        String privacyLabel = privacyOn ? "Turn the privacy screen off" : "Turn the privacy screen on: the Work PC's monitors look black and its speakers are muted";
        describeButton(privacyButton, canPrivacy ? privacyLabel : privacyLabel + " (" + privacyUnavailableReason() + ")");
    }

    /** Why windows cannot be gathered now, or null. */
    private String gatherUnavailableReason() {
        if (phase != Phase.LIVE) return "start the live view first";
        if (!controlAllowed) return "remote control is turned off on the Work PC";
        if (!gatherCapable) return "the Work PC's DeskFerry is too old";
        if (!controlActive) return "take control first";
        return gatherPending ? "moving" : null;
    }

    /** Main thread: gathers the Work PC's windows on the monitor shown, or asks which one. */
    private void gatherWindows() {
        String reason = gatherUnavailableReason();
        if (reason != null) {
            Toast.makeText(this, "Gather windows is unavailable: " + reason + ".", Toast.LENGTH_LONG).show();
            return;
        }
        if (!"all".equals(sharedDisplay)) {
            gatherWindowsOn(sharedDisplay);
            return;
        }
        String[] ids = new String[displays.length()];
        String[] labels = new String[ids.length];
        for (int i = 0; i < ids.length; i++) {
            JSONObject display = displays.optJSONObject(i);
            ids[i] = display == null ? "" : display.optString("id");
            labels[i] = display == null ? "" : displayLabel(display) + " " + display.optInt("width") + "\u00d7" + display.optInt("height");
        }
        new android.app.AlertDialog.Builder(this)
                .setTitle("Gather windows on")
                .setItems(labels, (dialog, which) -> gatherWindowsOn(ids[which]))
                .setNegativeButton("Cancel", null)
                .show();
    }

    private void gatherWindowsOn(String id) {
        Session from = session;
        String name = displayShortName(id);
        gatherPending = true;
        updateControls();
        try {
            boolean sent = sendCommand(new JSONObject().put("cmd", "gather_windows").put("display", id), (ok, result, error) -> mainHandler.post(() -> {
                if (session != from) return;
                gatherPending = false;
                updateControls();
                String text = ok && result != null ? gatherText(result.optInt("moved"), result.optInt("failed"), name)
                        : "Could not gather the windows: " + error;
                Toast.makeText(this, text, Toast.LENGTH_LONG).show();
            }));
            if (!sent) {
                gatherPending = false;
                updateControls();
            }
        } catch (Exception ex) {
            gatherPending = false;
            updateControls();
        }
    }

    /** How gathering windows went. */
    static String gatherText(int moved, int failed, String display) {
        String movedText = moved == 1 ? "1 window" : moved + " windows";
        String failedText = failed == 1 ? "1 window" : failed + " windows";
        if (moved == 0 && failed == 0) return "Every window is already on " + display + ".";
        if (failed == 0) return "Moved " + movedText + " to " + display + ".";
        if (moved == 0) return "Could not move " + failedText + " to " + display + ".";
        return "Moved " + movedText + " to " + display + "; " + failedText + " did not move.";
    }

    /** Why the privacy screen cannot be changed now. */
    private String privacyUnavailableReason() {
        if (phase != Phase.LIVE) return "start the live view first";
        if (privacyPending) return "changing";
        if (!controlAllowed) return "remote control is turned off on the Work PC";
        return "the Work PC's DeskFerry has no privacy screen";
    }

    /**
     * Main thread: turns the Work PC's privacy screen on or off. Its monitors
     * look black and its speakers are muted for people near it, while this
     * viewer still sees and hears everything.
     */
    private void togglePrivacy() {
        setPrivacy(!privacyOn, true);
    }

    /** Main thread: asks for the privacy screen on or off; save remembers your own choice. */
    private void setPrivacy(boolean enable, boolean save) {
        Session from = session;
        if (from == null || !from.live || !privacyCapable || privacyPending) return;
        privacyPending = true;
        updateControls();
        try {
            boolean sent = sendCommand(new JSONObject().put("cmd", "privacy").put("enable", enable), (ok, result, error) -> {
                if (session != from) return;
                privacyPending = false;
                if (!ok) {
                    showStatus("Could not change the privacy screen: " + error, Ui.Tone.NEUTRAL, "Privacy screen");
                } else {
                    privacyOn = result.optBoolean("privacy", enable);
                    if (save) saveToggle(TOGGLE_PRIVACY, privacyOn);
                }
                updateControls();
            });
            if (!sent) {
                privacyPending = false;
                updateControls();
            }
        } catch (Exception ex) {
            privacyPending = false;
            updateControls();
        }
    }

    /** An outlined icon toggle: tinted when on, dimmed when unavailable. */
    private void styleIconToggle(ImageButton button, boolean on, boolean available) {
        if (on) {
            button.setBackground(ui.shape(ui.primarySoft, ui.primary, 8));
            button.setImageTintList(ColorStateList.valueOf(ui.primary));
        } else {
            button.setBackground(ui.shape(ui.surface, ui.borderStrong, 8));
            button.setImageTintList(ColorStateList.valueOf(ui.textSecondary));
        }
        button.setAlpha(available ? 1f : 0.45f);
    }

    private void describeButton(ImageButton button, String description) {
        button.setContentDescription(description);
        if (Build.VERSION.SDK_INT >= 26) button.setTooltipText(description);
    }

    private String soundUnavailableReason() {
        if (phase != Phase.LIVE) return phase == Phase.LEGACY ? controlUnavailableReason() : "start the live view first";
        if (!AacAudioPlayer.available()) return "this device has no AAC audio decoder";
        return "the Work PC does not stream its sound; upgrade DeskFerry on it";
    }

    private String micUnavailableReason() {
        if (phase != Phase.LIVE) return phase == Phase.LEGACY ? controlUnavailableReason() : "start the live view first";
        if (!micCapable) {
            return controlAllowed
                    ? "the Work PC has no remote microphone; install VB-CABLE in DeskFerry Work Services"
                    : "remote control is turned off in the Work PC's DeskFerry settings";
        }
        return "take control first";
    }

    private String controlUnavailableReason() {
        if (phase == Phase.LEGACY) {
            return screenKey.isEmpty()
                    ? "save a room password for this destination to enable live control"
                    : "the Work PC runs an older DeskFerry that only offers a read-only view; upgrade it to enable control";
        }
        if (phase != Phase.LIVE) return "start the live view first";
        if (!controlAllowed) return "remote control is turned off in the Work PC's DeskFerry settings";
        return "";
    }

    private void applyCustomZoom() {
        String text = zoomInput.getText().toString().trim().replace("%", "");
        try {
            float value = Float.parseFloat(text);
            if (value < 10 || value > 1600) throw new NumberFormatException();
            imageView.setZoomPercent(value);
            mainHandler.removeCallbacks(saveZoomTask);
            zoomSavePending = false;
            HomePrefs.saveViewerZoom(this, destinationName(), value);
            zoomInput.clearFocus();
        } catch (NumberFormatException ex) {
            Toast.makeText(this, "Zoom must be from 10% through 1600%.", Toast.LENGTH_SHORT).show();
        }
    }

    /** Main thread: puts back this destination's remembered zoom; 0 is Auto Fit. */
    private void restoreZoom() {
        float zoom = HomePrefs.loadViewerZoom(this, destinationName());
        if (zoom == 0f) {
            showZoomValue(0f, true, false);
            return;
        }
        if (imageView != null) imageView.setZoomPercent(zoom);
        if (zoomInput != null) {
            zoomInput.setText(zoom == Math.round(zoom)
                    ? String.valueOf(Math.round(zoom))
                    : String.format(Locale.US, "%.1f", zoom));
        }
        showZoomValue(zoom, false, false);
    }

    private void savePendingZoom() {
        if (!zoomSavePending) return;
        zoomSavePending = false;
        HomePrefs.saveViewerZoom(this, destinationName(), pendingZoomPercent);
    }

    private void showZoomValue(float percent, boolean autoFit) {
        showZoomValue(percent, autoFit, false);
    }

    private void showZoomValue(float percent, boolean autoFit, boolean userInitiated) {
        runOnUiThread(() -> {
            if (zoomValue == null || zoomPreset == null) return;
            zoomValue.setText(autoFit ? "Auto Fit" : String.format(Locale.US, "%.1f%%", percent));
            int position = zoomPresetPosition(percent, autoFit);
            updatingZoomControls = true;
            zoomPreset.setSelection(position);
            updatingZoomControls = false;
            if (userInitiated && !autoFit) {
                pendingZoomPercent = percent;
                zoomSavePending = true;
                mainHandler.removeCallbacks(saveZoomTask);
                mainHandler.postDelayed(saveZoomTask, 500);
            }
        });
    }

    private int zoomPresetPosition(float percent, boolean autoFit) {
        if (autoFit) return 0;
        float[] values = new float[]{50, 75, 100, 125, 150, 200, 300, 400};
        for (int i = 0; i < values.length; i++) {
            if (Math.abs(percent - values[i]) < 0.05f) return i + 1;
        }
        return 9;
    }

    // ---- Transport ----------------------------------------------------------------------

    private void startLive() {
        stopLive(false);
        int run = ++generation;
        recoveryAttempts = 0;
        paired = false;
        closing = false;
        running = true;
        finalError = null;
        phase = Phase.CONNECTING;
        updateControls();
        showStatus("Connecting to the Work screen service...", Ui.Tone.WARNING, "Connecting");
        openStream(run);
    }

    /** Relay access for the screen stream: this view's relays, room proof and HTTP client. */
    private final ResumableRelayStream.Host relayHost = new ResumableRelayStream.Host() {
        @Override
        public List<String> relayUrls() {
            return relayUrls;
        }

        @Override
        public Request request(String relayUrl, String role) throws Exception {
            return new Request.Builder()
                    .url(RelayUrls.webSocketEndpoint(relayUrl))
                    .header("Authorization", "Bearer " + RelayUrls.roomToken(relayUrl, ""))
                    .header("X-DeskFerry-Role", role)
                    .header("X-TunnelDesktop-Role", role)
                    .header("X-DeskFerry-Room-Proof", roomProof)
                    .header("User-Agent", "DeskFerry-Android/" + BuildConfig.VERSION_NAME)
                    .build();
        }

        @Override
        public WebSocket open(Request request, WebSocketListener listener) {
            return new FallbackWebSocket(client, request, listener);
        }

        @Override
        public void log(String line) {
            Log.i(LOG_TAG, line);
        }
    };

    /**
     * Opens a screen session over a resumable relay stream. A dropped
     * transport resumes inside the stream without the session noticing; only
     * when that fails does the stream close and the view reconnect.
     */
    private void openStream(int run) {
        if (run != generation || closing) {
            return;
        }
        Session[] box = new Session[1];
        ResumableRelayStream created = new ResumableRelayStream(relayHost, "screen",
                data -> box[0].pipe.write(ByteString.of(data)),
                termination -> box[0].pipe.close(new EOFException("relay stream ended: " + termination)));
        box[0] = new Session(run, created, screenKey);
        stream = created;
        Thread connector = new Thread(() -> {
            try {
                String relay = created.connect();
                mainHandler.post(() -> onStreamPaired(run, created, box[0], relay));
            } catch (Exception ex) {
                created.close();
                mainHandler.post(() -> onStreamFailed(run, created, ex));
            }
        }, "DeskFerryScreenConnect");
        connector.setDaemon(true);
        connector.start();
    }

    private void onStreamPaired(int run, ResumableRelayStream paired, Session created, String relay) {
        if (run != generation || closing || paired != stream) {
            paired.close();
            return;
        }
        this.paired = true;
        created.relay = relay;
        session = created;
        setStatus("Connected through " + relay + "; waiting for the Work PC...", Ui.Tone.WARNING, "Connecting");
        created.start();
    }

    private void onStreamFailed(int run, ResumableRelayStream failed, Exception error) {
        if (run != generation || closing || failed != stream) {
            return;
        }
        ResumableRelayStream.SessionRejectedException rejection =
                error instanceof ResumableRelayStream.SessionRejectedException
                        ? (ResumableRelayStream.SessionRejectedException) error : null;
        if (rejection != null && rejection.retryAfterSeconds > 0) {
            stream = null;
            failed.close();
            phase = Phase.CONNECTING;
            updateControls();
            waitThenOpen(run, rejection.reason,
                    SystemClock.elapsedRealtime() + rejection.retryAfterSeconds * 1000L);
            return;
        }
        if ((rejection != null && rejection.terminal()) || recoveryAttempts == 0) {
            boolean explained = rejection != null && "service-disabled".equals(rejection.result)
                    && !rejection.reason.isEmpty();
            failFinal("Screen connection failed: " + (explained ? rejection.reason : message(error)));
            return;
        }
        recoverScreenSession(run, failed, "Screen reconnect failed", error);
    }

    /** Counts down the wait the Work PC asked for, then connects again. */
    private void waitThenOpen(int run, String reason, long at) {
        if (run != generation || closing || stream != null) return;
        long left = at - SystemClock.elapsedRealtime();
        if (left <= 0) {
            showStatus("Connecting to the Work screen service...", Ui.Tone.WARNING, "Connecting");
            openStream(run);
            return;
        }
        showStatus(reason + ". Connecting in " + (left + 999) / 1000 + " s...", Ui.Tone.WARNING, "Waiting");
        mainHandler.postDelayed(() -> waitThenOpen(run, reason, at), Math.min(left, 1000));
    }

    private void recoverScreenSession(int run, ResumableRelayStream failedStream, String label, Throwable failure) {
        if (Looper.myLooper() != Looper.getMainLooper()) {
            mainHandler.post(() -> recoverScreenSession(run, failedStream, label, failure));
            return;
        }
        if (run != generation || closing || failedStream != stream) return;
        String detail = message(failure);
        recoveryAttempts++;
        Log.w(LOG_TAG, label + ": " + detail + " recovery_attempt=" + recoveryAttempts, failure);
        stream = null;
        failedStream.close();
        endSession();
        paired = false;
        // Keep reconnecting until the user stops the view, like the Windows
        // and macOS viewers; the count resets once a session is live again.
        long delay = screenReconnectDelayMs(recoveryAttempts - 1);
        phase = Phase.CONNECTING;
        updateControls();
        showStatus(label + ": " + detail + ". Reconnecting in " + (delay / 1000) + " s...",
                Ui.Tone.WARNING, "Reconnecting");
        mainHandler.postDelayed(() -> {
            if (run == generation && !closing && stream == null) openStream(run);
        }, delay);
    }

    /** Why the Work PC ended a session, from the reason in its "ended" message. */
    static String endedText(String reason) {
        if ("stopped_at_work_pc".equals(reason)) return "the person at the Work PC stopped sharing the screen";
        return "the Work PC ended the screen session (" + reason + ")";
    }

    /** The wait before reconnect attempt n (from 0): 2, 4, 8, 16, then 30 seconds. */
    static long screenReconnectDelayMs(int attempt) {
        if (attempt >= 4) return 30_000;
        return 2_000L << Math.max(0, attempt);
    }

    /** Ends the current session without retrying and shows why. Safe from any thread. */
    private void failFinal(String text) {
        runOnUiThread(() -> {
            stopLive(false);
            finalError = text;
            phase = Phase.ERROR;
            updateControls();
            showStatus(text, Ui.Tone.DANGER, "Error");
        });
    }

    private void stopLive(boolean announce) {
        if (Looper.myLooper() != Looper.getMainLooper()) {
            mainHandler.post(() -> stopLive(announce));
            return;
        }
        releaseAllInput();
        generation++;
        closing = true;
        ResumableRelayStream value = stream;
        stream = null;
        endSession();
        if (value != null) value.close();
        running = false;
        if (announce) {
            phase = Phase.STOPPED;
            showStatus("Live view stopped.", Ui.Tone.NEUTRAL, "Stopped");
        }
        updateControls();
    }

    /** Main thread: forgets the current session and its control state. */
    private void endSession() {
        stopMic(false);
        Session value = session;
        session = null;
        if (value != null) value.cancel();
        audioCapable = false;
        audioTier = "";
        micCapable = false;
        privacyCapable = false;
        privacyOn = false;
        privacyPending = false;
        stopClipboardLink();
        clipboardCapable = false;
        audioNotice = null;
        clipboardNotice = null;
        pendingReplies.clear();
        pendingDisplay = null;
        mainHandler.removeCallbacks(pingTask);
        mainHandler.removeCallbacks(statsTask);
        if (controlActive || keyboardMode) setKeyboardMode(false);
        controlActive = false;
        fps = 0;
        kbps = 0;
        imageView.setCursor(false, 0, 0, null, 0, 0);
        for (Bitmap shape : cursorShapes.values()) {
            if (shape != null && !shape.isRecycled()) shape.recycle();
        }
        cursorShapes.clear();
    }

    // ---- Session ------------------------------------------------------------------------

    /** Blocking byte stream fed by WebSocket binary messages. */
    static final class StreamPipe extends InputStream {
        private final Buffer buffer = new Buffer();
        private boolean closed;
        private IOException failure;
        private long received;

        synchronized void write(ByteString bytes) {
            if (closed) return;
            buffer.write(bytes);
            received += bytes.size();
            notifyAll();
        }

        synchronized void close(IOException error) {
            if (closed) return;
            closed = true;
            failure = error;
            notifyAll();
        }

        synchronized long received() {
            return received;
        }

        @Override
        public synchronized int read() throws IOException {
            awaitData();
            return buffer.readByte() & 0xFF;
        }

        @Override
        public synchronized int read(byte[] target, int offset, int length) throws IOException {
            if (length == 0) return 0;
            awaitData();
            return buffer.read(target, offset, length);
        }

        @Override
        public synchronized int available() {
            return (int) Math.min(Integer.MAX_VALUE, buffer.size());
        }

        @Override
        public void close() {
            close(new EOFException("screen stream closed"));
        }

        private void awaitData() throws IOException {
            while (buffer.size() == 0) {
                if (closed) {
                    buffer.clear();
                    throw failure != null ? failure : new EOFException("screen stream closed");
                }
                try {
                    wait();
                } catch (InterruptedException ex) {
                    Thread.currentThread().interrupt();
                    throw new InterruptedIOException("screen stream interrupted");
                }
            }
        }
    }

    /** One drawing operation of a frame: a decoded tile or a solid fill. */
    private static final class DrawOp {
        final int x;
        final int y;
        final int w;
        final int h;
        final Bitmap tile;
        final int color;
        /** Where {@link #tile} goes back after drawing (video pictures), or null to recycle it. */
        final H264StreamDecoder.BitmapPool pool;

        DrawOp(int x, int y, int w, int h, Bitmap tile, int color) {
            this(x, y, w, h, tile, color, null);
        }

        DrawOp(int x, int y, int w, int h, Bitmap tile, int color, H264StreamDecoder.BitmapPool pool) {
            this.x = x;
            this.y = y;
            this.w = w;
            this.h = h;
            this.tile = tile;
            this.color = color;
            this.pool = pool;
        }

        void releaseTile() {
            if (tile == null || tile.isRecycled()) return;
            if (pool != null) {
                pool.release(tile);
            } else {
                tile.recycle();
            }
        }
    }

    /** A decoded frame waiting to be drawn on the main thread. */
    private static final class FrameBatch {
        final long seq;
        final int width;
        final int height;
        final boolean keyframe;
        final boolean legacy;
        final ArrayList<DrawOp> ops = new ArrayList<>();
        boolean lossless;

        FrameBatch(long seq, int width, int height, boolean keyframe, boolean legacy) {
            this.seq = seq;
            this.width = width;
            this.height = height;
            this.keyframe = keyframe;
            this.legacy = legacy;
        }

        void recycle() {
            for (DrawOp op : ops) op.releaseTile();
            ops.clear();
        }
    }

    private static final class HelloError extends IOException {
        HelloError(String message) {
            super(message);
        }
    }

    private final class Session implements Runnable {
        final int run;
        final ResumableRelayStream stream;
        volatile String relay = "";
        final StreamPipe pipe = new StreamPipe();
        final Semaphore frameSlots = new Semaphore(MAX_PENDING_FRAMES);
        private final String key;
        private final Object sendLock = new Object();
        private LiveScreenProtocol.RecordCipher sendCipher;
        private volatile boolean cancelled;
        private volatile boolean live;
        private Thread thread;
        /** Session thread only: the H.264 stream of encoding-4 rects. */
        private final H264StreamDecoder video = new H264StreamDecoder();
        private final Object keyframeLock = new Object();
        private long lastKeyframeRequest = -KEYFRAME_REQUEST_INTERVAL_MS;
        volatile boolean videoDroppedWhileSuspended;
        /** This session asked the Work PC for audio records. */
        volatile boolean audioRequested;
        /** Plays the audio records; null while the sound is off or the viewer is stopped. */
        private volatile ScreenAudio audio;
        /** This session listed audio_codecs: the Work PC sends adaptive (0x17) audio. */
        volatile boolean adaptiveAudio;
        private final Object audioLock = new Object();

        Session(int run, ResumableRelayStream stream, String key) {
            this.run = run;
            this.stream = stream;
            this.key = key;
        }

        void start() {
            thread = new Thread(this, "DeskFerryScreenSession");
            thread.setDaemon(true);
            thread.start();
        }

        void cancel() {
            cancelled = true;
            pipe.close(new EOFException("screen session closed"));
            frameSlots.release(MAX_PENDING_FRAMES);
            stopAudio();
        }

        /** Starts playing the audio records unless the session has ended. Any thread. */
        void startAudio() {
            synchronized (audioLock) {
                if (cancelled || audio != null) return;
                audio = adaptiveAudio ? new AdaptiveAudioPlayer() : new AacAudioPlayer();
            }
        }

        /** Stops and releases audio playback. Any thread. */
        void stopAudio() {
            ScreenAudio value;
            synchronized (audioLock) {
                value = audio;
                audio = null;
            }
            if (value != null) value.close();
        }

        /** Sends microphone PCM; dropped when the link cannot take it. Any thread. */
        void sendMic(byte[] pcm) {
            if (!live || cancelled) return;
            try {
                sendRecord(LiveScreenProtocol.REC_MIC, pcm);
            } catch (IOException ex) {
                if (!micDropLogged) Log.w(LOG_TAG, "screen microphone audio dropped: " + ex.getMessage());
                micDropLogged = true;
            }
        }

        private volatile boolean micDropLogged;

        boolean current() {
            return !cancelled && session == this && run == generation;
        }

        @Override
        public void run() {
            try {
                runSession();
            } catch (Throwable error) {
                if (cancelled) return;
                mainHandler.post(() -> onSessionFailed(this, error));
            }
        }

        private void runSession() throws Exception {
            DataInputStream in = new DataInputStream(pipe);
            LiveScreenProtocol.ClientHandshake handshake = null;
            JSONObject request = new JSONObject()
                    .put("mode", "stream")
                    .put("interval_ms", LEGACY_INTERVAL_MS)
                    .put("tile_size", 64);
            byte[] psk = ScreenKeys.decodeScreenKey(key);
            if (psk != null) {
                handshake = new LiveScreenProtocol.ClientHandshake(psk);
                JSONArray features = new JSONArray().put(LiveScreenProtocol.FEATURE_SCALED_JPEG);
                if (H264StreamDecoder.available()) features.put(LiveScreenProtocol.FEATURE_H264);
                // Always ask when this device can play it, so the Sound toggle can turn it on
                // later; a viewer whose sound is off turns it off right after the hello.
                audioRequested = AacAudioPlayer.available();
                if (audioRequested) features.put(LiveScreenProtocol.FEATURE_AUDIO);
                JSONArray audioCodecs = null;
                if (audioRequested) {
                    // Adaptive audio: the Work PC picks a tier from the connection, lossless
                    // only when this device decodes FLAC.
                    audioCodecs = new JSONArray();
                    if (AdaptiveAudioPlayer.flacAvailable()) audioCodecs.put(LiveScreenProtocol.AUDIO_CODEC_FLAC);
                    audioCodecs.put(LiveScreenProtocol.AUDIO_CODEC_AAC);
                    adaptiveAudio = true;
                }
                // The hello then carries the token of this session's clipboard channel.
                features.put(LiveScreenProtocol.FEATURE_CLIPBOARD_SYNC);
                request.put("protocol", LiveScreenProtocol.PROTOCOL)
                        .put("client", "viewer")
                        .put("name", deviceName)
                        .put("client_hello", ScreenKeys.base64Url(handshake.hello))
                        .put("features", features)
                        .put("min_fps", minFps);
                if (audioCodecs != null) request.put("audio_codecs", audioCodecs);
            }
            stream.writeNow((request.toString() + "\n").getBytes(StandardCharsets.UTF_8));
            JSONObject first = readLegacyMetadata(in);
            String type = first.optString("type");
            if ("hello".equals(type)) {
                JSONObject hello = first.optJSONObject("live");
                if (handshake == null || hello == null) throw new IOException("unexpected live screen hello");
                byte[] serverHello = ScreenKeys.base64UrlDecode(hello.optString("server_hello"));
                if (serverHello == null) throw new IOException("invalid live screen hello");
                LiveScreenProtocol.SessionKeys keys = handshake.finish(serverHello);
                LiveScreenProtocol.RecordCipher receive = new LiveScreenProtocol.RecordCipher(keys.s2c);
                synchronized (sendLock) {
                    sendCipher = new LiveScreenProtocol.RecordCipher(keys.c2s);
                }
                sendRecord(LiveScreenProtocol.REC_FINISH, keys.clientFinish);
                live = true;
                int width = hello.optInt("width");
                int height = hello.optInt("height");
                boolean allowed = hello.optBoolean("control_allowed");
                String version = hello.optString("version");
                JSONArray capabilities = hello.optJSONArray("capabilities");
                boolean sound = audioRequested && hasCapability(capabilities, LiveScreenProtocol.CAPABILITY_AUDIO);
                boolean mic = hasCapability(capabilities, LiveScreenProtocol.CAPABILITY_MIC);
                String clipToken = hasCapability(capabilities, LiveScreenProtocol.CAPABILITY_CLIPBOARD_SYNC)
                        ? hello.optString("clipboard_token", "") : "";
                boolean canDisplays = hasCapability(capabilities, "displays");
                boolean canCaret = hasCapability(capabilities, "caret");
                boolean canPrivacy = hasCapability(capabilities, "privacy");
                boolean canGather = hasCapability(capabilities, "gather_windows");
                mainHandler.post(() -> {
                    gatherCapable = canGather;
                    gatherPending = false;
                    privacyCapable = canPrivacy;
                    privacyOn = false;
                    privacyPending = false;
                });
                JSONArray helloDisplays = hello.optJSONArray("displays");
                String helloDisplay = hello.optString("display", "all");
                mainHandler.post(() -> onDisplaysStarted(canDisplays, canCaret, helloDisplays, helloDisplay));
                mainHandler.post(() -> onLiveStarted(this, width, height, allowed, version, sound, mic, clipToken));
                liveLoop(in, receive);
            } else if ("error".equals(type)) {
                throw new HelloError(first.optString("error", "screen session failed"));
            } else {
                mainHandler.post(() -> onLegacyStarted(this));
                while (true) {
                    FrameBatch batch = readLegacyFrame(in, first);
                    submitFrame(batch);
                    first = readLegacyMetadata(in);
                }
            }
        }

        private JSONObject readLegacyMetadata(DataInputStream in) throws Exception {
            int size = in.readInt();
            if (size <= 0 || size > 1024 * 1024) throw new IOException("invalid frame metadata size");
            byte[] metadata = new byte[size];
            in.readFully(metadata);
            return new JSONObject(new String(metadata, StandardCharsets.UTF_8));
        }

        private FrameBatch readLegacyFrame(DataInputStream in, JSONObject frame) throws Exception {
            String type = frame.optString("type");
            if ("error".equals(type)) throw new IOException(frame.optString("error", "screen capture failed"));
            int width = frame.getInt("width");
            int height = frame.getInt("height");
            if (width <= 0 || height <= 0 || width > 16384 || height > 16384) {
                throw new IOException("invalid screen dimensions");
            }
            boolean full = "full".equals(type);
            if (!full && !"delta".equals(type)) throw new IOException("unexpected screen frame " + type);
            FrameBatch batch = new FrameBatch(frame.optLong("seq"), width, height, full, true);
            batch.lossless = true;
            try {
                JSONArray rects = frame.optJSONArray("rects");
                int count = rects == null ? 0 : rects.length();
                long total = 0;
                for (int i = 0; i < count; i++) {
                    JSONObject rect = rects.getJSONObject(i);
                    int length = rect.getInt("length");
                    int x = rect.getInt("x");
                    int y = rect.getInt("y");
                    int w = rect.getInt("width");
                    int h = rect.getInt("height");
                    total += length;
                    if (length <= 0 || total > 256L * 1024 * 1024) throw new IOException("invalid screen tile length");
                    if (x < 0 || y < 0 || w <= 0 || h <= 0 || x + (long) w > width || y + (long) h > height) {
                        throw new IOException("invalid screen tile dimensions");
                    }
                    byte[] payload = new byte[length];
                    in.readFully(payload);
                    batch.ops.add(new DrawOp(x, y, w, h, decodeTile(payload, 0, length, w, h, false), 0));
                }
            } catch (Exception ex) {
                batch.recycle();
                throw ex;
            }
            return batch;
        }

        private void liveLoop(DataInputStream in, LiveScreenProtocol.RecordCipher receive) throws Exception {
            FrameBatch batch = null;
            try {
                while (!cancelled) {
                    byte[] plain = receive.read(in);
                    int length = plain.length - 1;
                    switch (plain[0]) {
                        case LiveScreenProtocol.REC_FRAME_START: {
                            LiveScreenProtocol.FrameStart start = LiveScreenProtocol.parseFrameStart(plain, 1, length);
                            if (batch != null) batch.recycle();
                            batch = new FrameBatch(start.seq, start.width, start.height, start.keyframe(), false);
                            break;
                        }
                        case LiveScreenProtocol.REC_RECTS: {
                            if (batch == null) throw new IOException("screen rects outside a frame");
                            decodeRects(batch, LiveScreenProtocol.parseRects(plain, 1, length));
                            break;
                        }
                        case LiveScreenProtocol.REC_FRAME_END: {
                            LiveScreenProtocol.FrameEnd end = LiveScreenProtocol.parseFrameEnd(plain, 1, length);
                            if (batch == null || end.seq != batch.seq) throw new IOException("invalid screen frame end");
                            batch.lossless = end.lossless();
                            FrameBatch ready = batch;
                            batch = null;
                            submitFrame(ready);
                            break;
                        }
                        case LiveScreenProtocol.REC_CURSOR: {
                            LiveScreenProtocol.Cursor cursor;
                            try {
                                cursor = LiveScreenProtocol.parseCursor(plain, 1, length);
                            } catch (IOException ignored) {
                                break;
                            }
                            Bitmap shape = null;
                            if (cursor.png.length > 0) {
                                shape = BitmapFactory.decodeByteArray(cursor.png, 0, cursor.png.length);
                                if (shape != null) shape.setDensity(Bitmap.DENSITY_NONE);
                            }
                            Bitmap decodedShape = shape;
                            mainHandler.post(() -> onCursor(this, cursor, decodedShape));
                            break;
                        }
                        case LiveScreenProtocol.REC_JSON: {
                            JSONObject message;
                            try {
                                message = new JSONObject(new String(plain, 1, length, StandardCharsets.UTF_8));
                            } catch (Exception ignored) {
                                break;
                            }
                            mainHandler.post(() -> onMessage(this, message));
                            break;
                        }
                        case LiveScreenProtocol.REC_AUDIO: {
                            // Only queued here; the player decodes on its own thread. A Work PC
                            // that ignores audio_codecs sends these to an adaptive player too.
                            ScreenAudio player = audio;
                            if (player instanceof AdaptiveAudioPlayer) {
                                ((AdaptiveAudioPlayer) player).offerLegacy(plain, 1, length);
                            } else if (player != null) {
                                player.offer(plain, 1, length);
                            }
                            break;
                        }
                        case LiveScreenProtocol.REC_AUDIO_TAGGED: {
                            ScreenAudio player = audio;
                            if (player instanceof AdaptiveAudioPlayer) player.offer(plain, 1, length);
                            break;
                        }
                        case LiveScreenProtocol.REC_PING:
                            sendRecord(LiveScreenProtocol.REC_PONG, java.util.Arrays.copyOfRange(plain, 1, plain.length));
                            break;
                        default:
                            break;
                    }
                }
            } finally {
                if (batch != null) batch.recycle();
                video.close();
                stopAudio();
            }
        }

        private void decodeRects(FrameBatch batch, List<LiveScreenProtocol.Rect> rects) throws Exception {
            boolean hasVideo = false;
            for (LiveScreenProtocol.Rect rect : rects) hasVideo |= rect.enc == LiveScreenProtocol.ENC_H264;
            if (hasVideo) {
                decodeRectsWithVideo(batch, rects);
                return;
            }
            if (rects.size() <= 1 || decoders == null) {
                for (LiveScreenProtocol.Rect rect : rects) batch.ops.add(decodeRect(rect));
                return;
            }
            ArrayList<Callable<DrawOp>> tasks = new ArrayList<>(rects.size());
            for (LiveScreenProtocol.Rect rect : rects) tasks.add(() -> decodeRect(rect));
            List<Future<DrawOp>> results = decoders.invokeAll(tasks);
            Exception failure = null;
            for (Future<DrawOp> result : results) {
                try {
                    batch.ops.add(result.get());
                } catch (Exception ex) {
                    if (failure == null) failure = ex;
                }
            }
            if (failure != null) throw failure;
        }

        /**
         * Decodes image rects on the decoder pool while this thread feeds the H.264 units in
         * order (the stream has state); the ops keep the rects' order and skipped units add none.
         */
        private void decodeRectsWithVideo(FrameBatch batch, List<LiveScreenProtocol.Rect> rects) throws Exception {
            int count = rects.size();
            int images = 0;
            for (LiveScreenProtocol.Rect rect : rects) if (rect.enc != LiveScreenProtocol.ENC_H264) images++;
            boolean parallel = images > 1 && decoders != null;
            DrawOp[] ops = new DrawOp[count];
            ArrayList<Future<DrawOp>> pending = new ArrayList<>();
            int[] pendingIndex = new int[count];
            Exception failure = null;
            try {
                if (parallel) {
                    for (int i = 0; i < count; i++) {
                        LiveScreenProtocol.Rect rect = rects.get(i);
                        if (rect.enc == LiveScreenProtocol.ENC_H264) continue;
                        pendingIndex[pending.size()] = i;
                        pending.add(decoders.submit(() -> decodeRect(rect)));
                    }
                }
                for (int i = 0; i < count; i++) {
                    LiveScreenProtocol.Rect rect = rects.get(i);
                    if (rect.enc == LiveScreenProtocol.ENC_H264) {
                        ops[i] = decodeVideo(rect);
                    } else if (!parallel && failure == null) {
                        try {
                            ops[i] = decodeRect(rect);
                        } catch (Exception ex) {
                            failure = ex;
                        }
                    }
                }
            } finally {
                for (int p = 0; p < pending.size(); p++) {
                    try {
                        ops[pendingIndex[p]] = pending.get(p).get();
                    } catch (Exception ex) {
                        if (failure == null) failure = ex;
                    }
                }
                for (DrawOp op : ops) if (op != null) batch.ops.add(op);
            }
            if (failure != null) throw failure;
        }

        /**
         * Feeds one H.264 access unit; returns its newest picture as a DrawOp, or null when no
         * picture is ready or the unit is skipped (before a stream start, after a decoder error,
         * or while the activity is stopped). A decoder error asks for a keyframe; never throws.
         */
        private DrawOp decodeVideo(LiveScreenProtocol.Rect rect) {
            if (rect.dataLength < 2) return null;
            boolean start = rect.videoStreamStart();
            if (videoSuspended) {
                if (video.active() || start) videoDroppedWhileSuspended = true;
                video.release();
                return null;
            }
            if (start) video.release();
            if (!video.active()) {
                if (!start) return null;
                try {
                    video.open(rect.w, rect.h, rect.data, rect.videoOffset(), rect.videoLength());
                } catch (IOException ex) {
                    Log.w(LOG_TAG, "screen video stream could not start: " + ex.getMessage());
                    requestKeyframe();
                    return null;
                }
            } else if (!video.matches(rect.w, rect.h)) {
                Log.w(LOG_TAG, "screen video unit does not match its stream size");
                video.release();
                requestKeyframe();
                return null;
            }
            try {
                Bitmap picture = video.decode(rect.data, rect.videoOffset(), rect.videoLength());
                if (picture == null) return null;
                return new DrawOp(rect.x, rect.y, rect.w, rect.h, picture, 0, video.pool());
            } catch (IOException ex) {
                Log.w(LOG_TAG, "screen video decoding failed: " + ex.getMessage());
                video.release();
                requestKeyframe();
                return null;
            }
        }

        /** Sends {"cmd":"refresh","keyframe":true}, at most once every two seconds. Any thread. */
        void requestKeyframe() {
            synchronized (keyframeLock) {
                long now = SystemClock.elapsedRealtime();
                if (now - lastKeyframeRequest < KEYFRAME_REQUEST_INTERVAL_MS) return;
                lastKeyframeRequest = now;
            }
            try {
                sendJson(new JSONObject().put("cmd", "refresh").put("keyframe", true));
            } catch (Exception ex) {
                Log.w(LOG_TAG, "screen keyframe request failed: " + ex.getMessage());
            }
        }

        private DrawOp decodeRect(LiveScreenProtocol.Rect rect) throws IOException {
            if (rect.enc == LiveScreenProtocol.ENC_SOLID) {
                return new DrawOp(rect.x, rect.y, rect.w, rect.h, null, rect.solidArgb());
            }
            return new DrawOp(rect.x, rect.y, rect.w, rect.h, decodeTile(rect.data, rect.dataOffset, rect.dataLength, rect.w, rect.h,
                    rect.enc == LiveScreenProtocol.ENC_JPEG_SCALED), 0);
        }

        private Bitmap decodeTile(byte[] data, int offset, int length, int width, int height, boolean scaled) throws IOException {
            BitmapFactory.Options options = new BitmapFactory.Options();
            options.inPreferredConfig = Bitmap.Config.ARGB_8888;
            Bitmap tile = BitmapFactory.decodeByteArray(data, offset, length, options);
            if (tile == null) throw new IOException("invalid screen tile image");
            boolean fits = scaled
                    ? tile.getWidth() > 0 && tile.getHeight() > 0 && tile.getWidth() <= width && tile.getHeight() <= height
                    : tile.getWidth() == width && tile.getHeight() == height;
            if (!fits) {
                tile.recycle();
                throw new IOException("screen tile does not match its size");
            }
            return tile;
        }

        /** Hands a decoded frame to the main thread, waiting while too many are queued. */
        private void submitFrame(FrameBatch batch) throws InterruptedException {
            frameSlots.acquire();
            if (cancelled) {
                batch.recycle();
                return;
            }
            mainHandler.post(() -> {
                try {
                    applyFrame(this, batch);
                } finally {
                    frameSlots.release();
                }
            });
        }

        void sendRecord(byte type, byte[] payload) throws IOException {
            synchronized (sendLock) {
                if (sendCipher == null) throw new IOException("live screen session is not ready");
                byte[] record = sendCipher.seal(type, payload);
                stream.writeNow(record);
            }
        }

        /** Sends a JSON command; never throws. */
        boolean sendJson(JSONObject command) {
            if (!live || cancelled) return false;
            try {
                sendRecord(LiveScreenProtocol.REC_JSON, command.toString().getBytes(StandardCharsets.UTF_8));
                return true;
            } catch (IOException ex) {
                Log.w(LOG_TAG, "screen command failed: " + ex.getMessage());
                return false;
            }
        }
    }

    private final Runnable pingTask = new Runnable() {
        @Override public void run() {
            Session value = session;
            if (value == null || !value.live) return;
            try {
                value.sendRecord(LiveScreenProtocol.REC_PING, LiveScreenProtocol.encodeSeq(System.nanoTime()));
            } catch (IOException ex) {
                Log.w(LOG_TAG, "screen ping failed: " + ex.getMessage());
            }
            mainHandler.postDelayed(this, PING_INTERVAL_MS);
        }
    };

    private final Runnable statsTask = new Runnable() {
        @Override public void run() {
            if (session == null) return;
            updateStats(false);
            mainHandler.postDelayed(this, 1000);
        }
    };

    private void onSessionFailed(Session failed, Throwable error) {
        if (!failed.current()) return;
        if (error instanceof LiveScreenProtocol.PasswordMismatchException) {
            failFinal(PASSWORD_MISMATCH_MESSAGE);
            return;
        }
        if (error instanceof HelloError) {
            failFinal("The Work PC refused the screen session: " + error.getMessage());
            return;
        }
        recoverScreenSession(failed.run, failed.stream, "Screen stream ended", error);
    }

    private void onLiveStarted(Session started, int width, int height, boolean allowed, String version,
                               boolean sound, boolean mic, String clipToken) {
        if (!started.current()) return;
        phase = Phase.LIVE;
        controlAllowed = allowed;
        controlActive = false;
        locked = false;
        recoveryAttempts = 0;
        audioCapable = sound;
        micCapable = mic;
        clipboardCapable = validClipboardToken(clipToken);
        if (clipboardCapable) startClipboardLink(started, clipToken);
        // Re-apply this destination's sound quality to every session.
        if (audioCapable) sendAudioQuality(false);
        if (audioCapable) {
            // The Work PC starts sending its sound right away.
            if (soundOn && !videoSuspended) {
                started.startAudio();
            } else {
                sendAudioCommand(false);
            }
        }
        restoreSessionToggles();
        applyPendingDisplay();
        startStats();
        mainHandler.removeCallbacks(pingTask);
        mainHandler.postDelayed(pingTask, PING_INTERVAL_MS);
        updateControls();
        refreshStatusLine();
        Log.i(LOG_TAG, "live screen session through " + started.relay + " size=" + width + "x" + height
                + " control_allowed=" + allowed + " work_version=" + version + " audio=" + sound + " mic=" + mic + " clipboard_sync=" + clipboardCapable);
    }

    static boolean hasCapability(JSONArray capabilities, String name) {
        if (capabilities == null) return false;
        for (int i = 0; i < capabilities.length(); i++) {
            if (name.equals(capabilities.optString(i))) return true;
        }
        return false;
    }

    private void onLegacyStarted(Session started) {
        if (!started.current()) return;
        phase = Phase.LEGACY;
        controlAllowed = false;
        controlActive = false;
        recoveryAttempts = 0;
        startStats();
        updateControls();
        refreshStatusLine();
    }

    private void startStats() {
        statWindowStart = SystemClock.elapsedRealtime();
        statFrames = 0;
        Session value = session;
        statReceivedStart = value == null ? 0 : value.pipe.received();
        mainHandler.removeCallbacks(statsTask);
        mainHandler.postDelayed(statsTask, 1000);
    }

    /** Main thread: draws a decoded frame into the framebuffer, presents it, and acks it. */
    private void applyFrame(Session from, FrameBatch batch) {
        if (!from.current() || isDestroyed()) {
            batch.recycle();
            return;
        }
        try {
            boolean resized = current == null || current.getWidth() != batch.width || current.getHeight() != batch.height;
            if (resized) {
                // Like the Go client, a live frame of a new size starts a new framebuffer; a legacy
                // delta needs its full frame first.
                if (batch.legacy && !batch.keyframe) {
                    throw new IllegalStateException("received a screen delta before its full frame");
                }
                Bitmap previous = current;
                current = Bitmap.createBitmap(batch.width, batch.height, Bitmap.Config.ARGB_8888);
                current.setDensity(Bitmap.DENSITY_NONE);
                current.eraseColor(Color.BLACK);
                currentCanvas = new Canvas(current);
                imageView.setImageBitmap(current);
                if (previous != null && !previous.isRecycled()) previous.recycle();
            } else if (batch.keyframe) {
                current.eraseColor(Color.BLACK);
            }
            for (DrawOp op : batch.ops) {
                if (op.x < 0 || op.y < 0 || op.x + op.w > batch.width || op.y + op.h > batch.height) {
                    throw new IllegalStateException("screen rect outside the framebuffer");
                }
                if (op.tile != null) {
                    if (op.tile.getWidth() == op.w && op.tile.getHeight() == op.h) {
                        currentCanvas.drawBitmap(op.tile, op.x, op.y, srcPaint);
                    } else {
                        currentCanvas.drawBitmap(op.tile, null, new Rect(op.x, op.y, op.x + op.w, op.y + op.h), scaledPaint);
                    }
                } else {
                    fillPaint.setColor(op.color);
                    currentCanvas.drawRect(op.x, op.y, op.x + op.w, op.y + op.h, fillPaint);
                }
            }
            imageView.invalidate();
            if (emptyView != null) emptyView.setVisibility(View.GONE);
        } catch (Exception ex) {
            batch.recycle();
            recoverScreenSession(from.run, from.stream, "Screen frame failed", ex);
            return;
        }
        batch.recycle();
        if (!batch.legacy) {
            try {
                from.sendRecord(LiveScreenProtocol.REC_ACK, LiveScreenProtocol.encodeSeq(batch.seq));
            } catch (IOException ex) {
                Log.w(LOG_TAG, "screen ack failed: " + ex.getMessage());
            }
        }
        updateStats(true);
    }

    /** Main thread: frame rate and received bit rate (all screen bytes) over about a second. */
    private void updateStats(boolean frame) {
        if (frame) statFrames++;
        long now = SystemClock.elapsedRealtime();
        long elapsed = now - statWindowStart;
        if (elapsed >= 1000) {
            Session value = session;
            long received = value == null ? statReceivedStart : value.pipe.received();
            fps = statFrames * 1000.0 / elapsed;
            kbps = Math.max(0, received - statReceivedStart) * 8.0 / elapsed;
            statFrames = 0;
            statReceivedStart = received;
            statWindowStart = now;
            refreshStatusLine();
        }
    }

    private void onCursor(Session from, LiveScreenProtocol.Cursor cursor, Bitmap shape) {
        if (!from.current()) {
            if (shape != null) shape.recycle();
            return;
        }
        if (shape != null) {
            Bitmap old = cursorShapes.put(cursor.shapeId, shape);
            if (old != null && old != shape && !old.isRecycled()) old.recycle();
        }
        imageView.setCursor(cursor.visible, cursor.x, cursor.y, cursorShapes.get(cursor.shapeId), cursor.hotX, cursor.hotY);
    }

    private void onMessage(Session from, JSONObject message) {
        if (!from.current()) return;
        String type = message.optString("type");
        if ("reply".equals(type)) {
            ReplyHandler handler = pendingReplies.remove(message.optLong("id"));
            if (handler != null) {
                JSONObject result = message.optJSONObject("result");
                handler.onReply(message.optBoolean("ok"), result == null ? new JSONObject() : result, message.optString("error"));
            }
        } else if ("ended".equals(type)) {
            // The Work PC ended the session on purpose (its user stopped
            // sharing): stop instead of reconnecting.
            String text = endedText(message.optString("reason"));
            Log.i(LOG_TAG, "screen session ended: " + text);
            stopLive(false);
            phase = Phase.STOPPED;
            updateControls();
            showStatus("Stopped: " + text + ". Tap Start to view it again.", Ui.Tone.NEUTRAL, "Stopped");
        } else if ("status".equals(type)) {
            controlAllowed = message.optBoolean("control_allowed", controlAllowed);
            boolean active = message.optBoolean("control_active", controlActive);
            boolean wasActive = controlActive;
            if (controlActive && !active && keyboardMode) setKeyboardMode(false);
            // The Work PC ends the microphone with control.
            if (!active) stopMic(false);
            if (active && !controlActive) noteClipboardBaseline();
            controlActive = active;
            if (active && !wasActive) {
                restoreMic();
                restoreKeyboard();
            }
            locked = message.optBoolean("locked", false);
            desktop = message.optString("desktop", "");
            viewers = message.optInt("viewers", 0);
            audioTier = message.optString("audio_tier", audioTier);
            if (!privacyPending) privacyOn = message.optBoolean("privacy", false);
            JSONArray statusDisplays = message.optJSONArray("displays");
            if (statusDisplays != null) showDisplays(statusDisplays, message.optString("display", sharedDisplay));
            updateControls();
            refreshStatusLine();
        }
    }

    /** Main thread: the status line with live statistics and the Work desktop state. */
    private void refreshStatusLine() {
        if (phase != Phase.LIVE && phase != Phase.LEGACY) return;
        StringBuilder text = new StringBuilder();
        String size = current == null ? "" : current.getWidth() + "×" + current.getHeight();
        String rates = String.format(Locale.US, "%.0f fps · %.0f kbps", fps, kbps);
        Ui.Tone tone;
        String chip;
        if (phase == Phase.LIVE) {
            text.append("Live · ").append(rates);
            if (!size.isEmpty()) text.append(" · ").append(size);
            if (controlActive) text.append(" · You are in control");
            if (audioCapable && soundOn && !audioTier.isEmpty()) text.append(" · Sound ").append(audioTier);
            if (micActive) text.append(" · Microphone on");
            if (viewers > 1) text.append(" · ").append(viewers).append(" viewers");
            if (locked) {
                text.append(" · Work PC is locked");
                tone = Ui.Tone.WARNING;
                chip = "Locked";
            } else {
                if (!desktop.isEmpty() && !"Default".equalsIgnoreCase(desktop)) {
                    text.append(" · Secure desktop (").append(desktop).append(")");
                }
                tone = Ui.Tone.SUCCESS;
                chip = controlActive ? "Controlling" : "Live";
            }
        } else {
            text.append("Read-only view · ").append(rates);
            if (!size.isEmpty()) text.append(" · ").append(size);
            text.append(screenKey.isEmpty()
                    ? " · Save a room password for this destination to enable live control."
                    : " · The Work PC runs an older DeskFerry; upgrade it to enable live control.");
            tone = Ui.Tone.INFO;
            chip = "Read-only";
        }
        if (clipboardNotice != null) {
            if (SystemClock.elapsedRealtime() < clipboardNoticeUntil) {
                text.insert(0, clipboardNotice + " · ");
            } else {
                clipboardNotice = null;
            }
        }
        if (audioNotice != null) {
            if (SystemClock.elapsedRealtime() < audioNoticeUntil) {
                text.insert(0, audioNotice + " · ");
                if (tone == Ui.Tone.SUCCESS) tone = Ui.Tone.WARNING;
            } else {
                audioNotice = null;
            }
        }
        showStatus(text.toString(), tone, chip);
    }

    /** Main thread: shows an audio or microphone problem at the start of the status line for a while. */
    private void showAudioNotice(String text) {
        audioNotice = text;
        audioNoticeUntil = SystemClock.elapsedRealtime() + AUDIO_NOTICE_MS;
        if (phase == Phase.LIVE || phase == Phase.LEGACY) {
            refreshStatusLine();
        } else {
            Toast.makeText(this, text, Toast.LENGTH_LONG).show();
        }
    }

    // ---- Commands -----------------------------------------------------------------------

    /** Main thread: sends a command, optionally with an id whose reply goes to {@code handler}. */
    private boolean sendCommand(JSONObject command, ReplyHandler handler) {
        Session value = session;
        if (value == null || !value.live) return false;
        long id = 0;
        try {
            if (handler != null) {
                id = nextCommandId.incrementAndGet();
                command.put("id", id);
                pendingReplies.put(id, handler);
            }
        } catch (Exception ignored) {
            return false;
        }
        if (!value.sendJson(command)) {
            if (id != 0) pendingReplies.remove(id);
            return false;
        }
        return true;
    }

    private void sendInput(JSONObject... events) {
        if (!controlActive) return;
        try {
            JSONArray array = new JSONArray();
            for (JSONObject event : events) array.put(event);
            sendCommand(new JSONObject().put("cmd", "input").put("events", array), null);
        } catch (Exception ex) {
            Log.w(LOG_TAG, "screen input failed: " + ex.getMessage());
        }
    }

    private void releaseAllInput() {
        Session value = session;
        if (value == null || !value.live || !controlActive) return;
        try {
            JSONArray events = new JSONArray().put(new JSONObject().put("t", "release_all"));
            sendCommand(new JSONObject().put("cmd", "input").put("events", events), null);
        } catch (Exception ignored) {
        }
        stickyCtrl = stickyAlt = stickyWin = false;
        updateModifierKeys();
    }

    // ---- Remembered toggles -------------------------------------------------------------

    static final String TOGGLE_SOUND = "sound";
    static final String TOGGLE_CLIPBOARD_SYNC = "clipboard_sync";
    static final String TOGGLE_CONTROL = "control";
    static final String TOGGLE_MICROPHONE = "microphone";
    static final String TOGGLE_PRIVACY = "privacy";
    static final String TOGGLE_FULLSCREEN = "fullscreen";
    static final String TOGGLE_KEYBOARD = "keyboard";

    /** Remembers one of your own toggle choices for this destination. */
    private void saveToggle(String name, boolean on) {
        HomePrefs.saveViewerToggle(this, destinationName(), name, on);
    }

    private boolean savedToggle(String name) {
        return HomePrefs.loadViewerToggle(this, destinationName(), name, false);
    }

    /**
     * Main thread: a session went live; puts back control and the privacy screen as you left
     * them. The microphone follows once control is confirmed. A choice the Work PC does not
     * allow is skipped and stays remembered.
     */
    private void restoreSessionToggles() {
        boolean control = savedToggle(TOGGLE_CONTROL), privacy = savedToggle(TOGGLE_PRIVACY), mic = savedToggle(TOGGLE_MICROPHONE);
        if (!control && !privacy && !mic) return;
        if (!controlAllowed) {
            showStatus("Remote control is turned off on the Work PC, so your saved control, privacy screen and microphone choices wait until it is allowed.",
                    Ui.Tone.NEUTRAL, "Remembered settings");
            return;
        }
        if (privacy && privacyCapable && !privacyOn) setPrivacy(true, false);
        if (control && !controlActive) setControl(true, false);
    }

    /** Main thread: control was just taken; turns the microphone back on if you left it on. */
    private void restoreMic() {
        if (!savedToggle(TOGGLE_MICROPHONE) || micActive || micPending || !micCapable) return;
        if (checkSelfPermission(Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) return;
        startMic();
    }

    private void toggleControl() {
        if (phase != Phase.LIVE || !controlAllowed) {
            Toast.makeText(this, "Control is unavailable: " + controlUnavailableReason() + ".", Toast.LENGTH_LONG).show();
            return;
        }
        setControl(!controlActive, true);
    }

    /**
     * Main thread: takes or returns control; save remembers your own choice. Taking control
     * this way also puts back the remembered microphone.
     */
    private void setControl(boolean enable, boolean save) {
        if (!enable) {
            releaseAllInput();
            // The Work PC ends the microphone together with control.
            stopMic(false);
        }
        try {
            boolean sent = sendCommand(new JSONObject().put("cmd", "control").put("enable", enable), (ok, result, error) -> {
                if (ok) {
                    boolean wasActive = controlActive;
                    controlActive = result.optBoolean("control_active", enable);
                    if (controlActive && !wasActive) noteClipboardBaseline();
                    if (!controlActive) {
                        setKeyboardMode(false);
                        stopMic(false);
                    }
                    if (save) saveToggle(TOGGLE_CONTROL, controlActive);
                    if (controlActive && !wasActive) {
                        restoreMic();
                        restoreKeyboard();
                    }
                    Toast.makeText(this, controlActive
                            ? "You are in control. Tap to click, long-press to right-click, two fingers to scroll."
                            : "Control returned to the Work PC.", Toast.LENGTH_SHORT).show();
                } else {
                    Toast.makeText(this, describeError(error), Toast.LENGTH_LONG).show();
                }
                updateControls();
                refreshStatusLine();
            });
            if (!sent) Toast.makeText(this, "The screen session is not connected.", Toast.LENGTH_SHORT).show();
        } catch (Exception ex) {
            Toast.makeText(this, ex.getMessage(), Toast.LENGTH_SHORT).show();
        }
    }

    // ---- Sound and microphone -----------------------------------------------------------

    private void toggleSound() {
        if (phase != Phase.LIVE || !audioCapable) {
            Toast.makeText(this, "Sound is unavailable: " + soundUnavailableReason() + ".", Toast.LENGTH_LONG).show();
            return;
        }
        soundOn = !soundOn;
        saveToggle(TOGGLE_SOUND, soundOn);
        Session value = session;
        if (value != null) {
            if (soundOn && !videoSuspended) value.startAudio(); else value.stopAudio();
        }
        sendAudioCommand(soundOn);
        updateControls();
    }

    /** Main thread: turns the Work PC's sound on or off for this session. */
    private void sendAudioCommand(boolean enable) {
        Session from = session;
        try {
            sendCommand(new JSONObject().put("cmd", "audio").put("enable", enable), (ok, result, error) -> {
                if (ok || session != from || !enable) {
                    if (!ok) Log.w(LOG_TAG, "screen audio off failed: " + error);
                    return;
                }
                // The Work PC could not start its sound: show why and leave the toggle off.
                soundOn = false;
                from.stopAudio();
                showAudioNotice("Sound: " + describeError(error));
                updateControls();
            });
        } catch (Exception ex) {
            Log.w(LOG_TAG, "screen audio command failed: " + ex.getMessage());
        }
    }

    private void toggleMic() {
        if (micActive || micPending) {
            stopMic(true);
            saveToggle(TOGGLE_MICROPHONE, false);
            return;
        }
        if (phase == Phase.LIVE && controlActive && micCapable) saveToggle(TOGGLE_MICROPHONE, true);
        if (phase != Phase.LIVE || !controlActive || !micCapable) {
            Toast.makeText(this, "The microphone is unavailable: " + micUnavailableReason() + ".", Toast.LENGTH_LONG).show();
            return;
        }
        if (checkSelfPermission(Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[]{Manifest.permission.RECORD_AUDIO}, REQUEST_RECORD_AUDIO);
            return;
        }
        startMic();
    }

    @Override
    public void onRequestPermissionsResult(int requestCode, String[] permissions, int[] results) {
        super.onRequestPermissionsResult(requestCode, permissions, results);
        if (requestCode != REQUEST_RECORD_AUDIO) return;
        boolean granted = results.length > 0 && results[0] == PackageManager.PERMISSION_GRANTED;
        if (!granted) {
            showAudioNotice("Microphone: permission denied; allow DeskFerry to record audio in Android settings");
            return;
        }
        if (phase == Phase.LIVE && controlActive && micCapable && !micActive && !micPending) startMic();
    }

    /** Main thread: asks the Work PC for its remote microphone and, once accepted, starts capturing. */
    private void startMic() {
        Session from = session;
        if (from == null || !from.live) return;
        int request = ++micRequest;
        micPending = true;
        try {
            boolean sent = sendCommand(new JSONObject().put("cmd", "mic").put("enable", true), (ok, result, error) -> {
                if (request != micRequest || session != from) return;
                micPending = false;
                if (!ok || !result.optBoolean("mic", true)) {
                    showAudioNotice("Microphone: " + micErrorText(error));
                    updateControls();
                    return;
                }
                if (!controlActive) {
                    updateControls();
                    return;
                }
                try {
                    micCapture = MicCapture.start(from::sendMic,
                            message -> mainHandler.post(() -> onMicFailed(from, request, message)));
                    micActive = true;
                } catch (IOException ex) {
                    sendMicOff();
                    showAudioNotice("Microphone: " + ex.getMessage());
                }
                updateControls();
                refreshStatusLine();
            });
            if (!sent) {
                micPending = false;
                showAudioNotice("Microphone: the screen session is not connected");
            }
        } catch (Exception ex) {
            micPending = false;
            showAudioNotice("Microphone: " + ex.getMessage());
        }
        updateControls();
    }

    private void onMicFailed(Session from, int request, String message) {
        if (session != from || request != micRequest || !micActive) return;
        stopMic(true);
        showAudioNotice("Microphone: " + message);
    }

    /**
     * Main thread: stops capturing. With {@code notify}, also tells the Work PC, but only while
     * control is still on (the Work PC ends the microphone with control by itself).
     */
    private void stopMic(boolean notify) {
        boolean wasOn = micActive || micPending;
        micRequest++;
        micActive = false;
        micPending = false;
        MicCapture capture = micCapture;
        micCapture = null;
        if (capture != null) capture.close();
        if (!wasOn) return;
        if (notify && controlActive) sendMicOff();
        updateControls();
        refreshStatusLine();
    }

    private void sendMicOff() {
        try {
            sendCommand(new JSONObject().put("cmd", "mic").put("enable", false), null);
        } catch (Exception ex) {
            Log.w(LOG_TAG, "screen microphone off failed: " + ex.getMessage());
        }
    }

    /** The status text for a refused microphone request. */
    static String micErrorText(String error) {
        String value = error == null ? "" : error.trim();
        int colon = value.indexOf(':');
        String code = colon < 0 ? value : value.substring(0, colon).trim();
        switch (code) {
            case "control_not_enabled": return "take control before sending your microphone";
            case "unsupported": return "the Work PC has no remote microphone; install VB-CABLE in DeskFerry Work Services";
            case "failed":
                if (colon >= 0 && colon + 1 < value.length()) return value.substring(colon + 1).trim();
                return "the Work PC's remote microphone is not available";
            default: {
                String text = describeError(error);
                return text.isEmpty() ? text : Character.toLowerCase(text.charAt(0)) + text.substring(1);
            }
        }
    }

    static String minFpsLabel(int value) {
        return value == 0 ? "Min fps: lossless" : "Min fps: " + value;
    }

    private String destinationName() {
        return empty(getIntent().getStringExtra(EXTRA_DESTINATION));
    }

    // ---- Displays and the text cursor ---------------------------------------------------

    /** Main thread: control was just taken; reopens the keyboard if you left it on. */
    private void restoreKeyboard() {
        if (!savedToggle(TOGGLE_KEYBOARD) || keyboardMode || !controlActive) return;
        setKeyboardMode(true);
    }

    /**
     * Main thread: a live session is starting; shows its monitors and remembers which one
     * to share. The hello arrives before the session is marked live, so the remembered
     * display is applied from onLiveStarted (or when a later status lists it), not here.
     */
    private void onDisplaysStarted(boolean canDisplays, boolean canCaret, JSONArray list, String shared) {
        displaysCapable = canDisplays;
        caretCapable = canCaret;
        displays = new JSONArray();
        sharedDisplay = "all";
        String wanted = loadDisplay();
        pendingDisplay = canDisplays && wanted != null && !wanted.isEmpty()
                && !wanted.equalsIgnoreCase(shared) ? wanted : null;
        showDisplays(list == null ? new JSONArray() : list, shared);
        if (keyboardMode) followCaretSoon(300);
    }

    static boolean shouldSendDisplay(boolean capable, boolean live, String wanted, String shared, boolean known) {
        return capable && live && known && wanted != null && !wanted.isEmpty()
                && !wanted.equalsIgnoreCase(shared);
    }

    /** Main thread: shares the remembered display once the session can take the command. */
    private void applyPendingDisplay() {
        if (pendingDisplay == null) return;
        if (pendingDisplay.equalsIgnoreCase(sharedDisplay)) {
            pendingDisplay = null;
            return;
        }
        if (!shouldSendDisplay(displaysCapable, phase == Phase.LIVE, pendingDisplay, sharedDisplay,
                displayKnown(pendingDisplay))) return;
        String wanted = pendingDisplay;
        pendingDisplay = null;
        sendDisplay(wanted);
    }

    /** Main thread: updates the Display button from the Work PC's monitors. */
    private void showDisplays(JSONArray list, String shared) {
        displays = list;
        sharedDisplay = shared == null || shared.isEmpty() ? "all" : shared;
        if (displayButton != null) {
            displayButton.setVisibility(displaysCapable && list.length() > 1 ? View.VISIBLE : View.GONE);
            displayButton.setText(displayShortName(sharedDisplay));
            gatherButton.setVisibility(displayButton.getVisibility());
        }
        applyPendingDisplay();
    }

    private boolean displayKnown(String id) {
        if ("all".equals(id)) return true;
        for (int i = 0; i < displays.length(); i++) {
            JSONObject display = displays.optJSONObject(i);
            if (display != null && id.equalsIgnoreCase(display.optString("id"))) return true;
        }
        return false;
    }

    private String displayShortName(String id) {
        if ("all".equals(id)) return "All monitors";
        for (int i = 0; i < displays.length(); i++) {
            JSONObject display = displays.optJSONObject(i);
            if (display != null && id.equalsIgnoreCase(display.optString("id"))) return display.optString("name", "Display");
        }
        return "All monitors";
    }

    /** A monitor's label, such as "Display 2"; no resolution, to keep the list narrow. */
    static String displayLabel(JSONObject display) {
        return displayLabel(display.optString("name", "Display"));
    }

    static String displayLabel(String name) {
        return name;
    }

    /** Main thread: lets the user pick every monitor or one. */
    private void showDisplayChooser() {
        String[] ids = new String[displays.length() + 1];
        String[] labels = new String[ids.length];
        ids[0] = "all";
        labels[0] = "All monitors";
        int checked = 0;
        for (int i = 0; i < displays.length(); i++) {
            JSONObject display = displays.optJSONObject(i);
            ids[i + 1] = display == null ? "" : display.optString("id");
            labels[i + 1] = display == null ? "" : displayLabel(display);
            if (ids[i + 1].equalsIgnoreCase(sharedDisplay)) checked = i + 1;
        }
        new android.app.AlertDialog.Builder(this)
                .setTitle("Display")
                .setSingleChoiceItems(labels, checked, (dialog, which) -> {
                    dialog.dismiss();
                    pendingDisplay = null;
                    saveDisplay(ids[which]);
                    sendDisplay(ids[which]);
                })
                .setNegativeButton("Cancel", null)
                .show();
    }

    private String displayPreferenceKey() {
        return "display:" + destinationName().toLowerCase(java.util.Locale.ROOT);
    }

    private String loadDisplay() {
        return getSharedPreferences("screen_viewer", MODE_PRIVATE).getString(displayPreferenceKey(), "all");
    }

    private void saveDisplay(String id) {
        getSharedPreferences("screen_viewer", MODE_PRIVATE).edit().putString(displayPreferenceKey(), id).apply();
    }

    /** Main thread: sends {"cmd":"display","display":id}. */
    private void sendDisplay(String id) {
        if (!displaysCapable) return;
        if (phase != Phase.LIVE) {
            // Chosen while still connecting: share it once the session is live.
            pendingDisplay = id;
            return;
        }
        Session from = session;
        try {
            sendCommand(new JSONObject().put("cmd", "display").put("display", id), (ok, result, error) -> {
                if (session != from) return;
                if (!ok) {
                    mainHandler.post(() -> showStatus("The Work PC cannot show that display: " + error, Ui.Tone.WARNING, "Display"));
                    return;
                }
                String shared = result == null ? id : result.optString("display", id);
                mainHandler.post(() -> showDisplays(displays, shared));
            });
        } catch (Exception ex) {
            Log.w(LOG_TAG, "screen display failed: " + ex.getMessage());
        }
    }

    /** Main thread: asks for the text cursor after delayMs, replacing an earlier request. */
    private void followCaretSoon(long delayMs) {
        if (imageView == null) return;
        imageView.removeCallbacks(caretFollow);
        imageView.postDelayed(caretFollow, delayMs);
    }

    /** Main thread: asks the Work PC where the text cursor is and pans the view to show it. */
    private void requestCaretPan() {
        if (!keyboardMode || !caretCapable || phase != Phase.LIVE) return;
        Session from = session;
        try {
            sendCommand(new JSONObject().put("cmd", "caret"), (ok, result, error) -> {
                if (!ok || session != from || result == null) return;
                JSONArray rect = result.optJSONArray("rect");
                if (rect == null || rect.length() != 4) return;
                int x = rect.optInt(0), y = rect.optInt(1), w = rect.optInt(2), h = rect.optInt(3);
                mainHandler.post(() -> {
                    if (keyboardMode && imageView != null) imageView.ensureVisible(x, y, w, h, dp(24));
                });
            });
        } catch (Exception ex) {
            Log.w(LOG_TAG, "screen caret failed: " + ex.getMessage());
        }
    }

    /** Main thread: lets the user pick Adaptive or a fixed sound quality tier. */
    private void showSoundQualityChooser() {
        java.util.List<String> choices = AudioQuality.choices(AdaptiveAudioPlayer.flacAvailable());
        String[] labels = new String[choices.size()];
        for (int i = 0; i < labels.length; i++) labels[i] = AudioQuality.label(choices.get(i));
        new android.app.AlertDialog.Builder(this)
                .setTitle("Sound quality")
                .setSingleChoiceItems(labels, Math.max(0, choices.indexOf(audioQuality)), (dialog, which) -> {
                    dialog.dismiss();
                    setAudioQuality(choices.get(which));
                })
                .setNegativeButton("Cancel", null)
                .show();
    }

    /** Main thread: saves the sound quality for this destination and tells the Work PC. */
    private void setAudioQuality(String tier) {
        audioQuality = tier;
        soundQualityButton.setText(AudioQuality.buttonLabel(tier));
        HomePrefs.saveAudioQuality(this, destinationName(), tier);
        if (phase == Phase.LIVE && audioCapable) sendAudioQuality(true);
    }

    /**
     * Main thread: sends {"cmd":"audio_quality","tier":...}. A refusal shows in the status line;
     * at session start a Work PC that does not know the command is only logged while the choice is
     * Adaptive, which is what it does anyway.
     */
    private void sendAudioQuality(boolean chosen) {
        String tier = audioQuality;
        Session from = session;
        try {
            sendCommand(new JSONObject().put("cmd", "audio_quality").put("tier", tier), (ok, result, error) -> {
                if (ok || session != from) return;
                Log.w(LOG_TAG, "screen audio_quality " + tier + " refused: " + error);
                if (chosen || !AudioQuality.ADAPTIVE.equals(tier)) showAudioNotice(AudioQuality.errorText(tier, error));
            });
        } catch (Exception ex) {
            Log.w(LOG_TAG, "screen audio_quality failed: " + ex.getMessage());
        }
    }

    private String minFpsPreferenceKey() {
        return "min_fps:" + empty(getIntent().getStringExtra(EXTRA_DESTINATION)).toLowerCase(java.util.Locale.ROOT);
    }

    private int loadMinFps() {
        int value = getSharedPreferences("screen_viewer", MODE_PRIVATE).getInt(minFpsPreferenceKey(), DEFAULT_MIN_FPS);
        return value < 0 || value > MAX_MIN_FPS ? DEFAULT_MIN_FPS : value;
    }

    private void showMinFpsChooser() {
        final int[] values = {0, 15, 24, 30, 45, 60};
        String[] labels = {"0 (lossless: never compress)", "15", "24", "30", "45", "60", "Custom…"};
        new android.app.AlertDialog.Builder(this)
                .setTitle("Minimum frames per second")
                .setItems(labels, (dialog, which) -> {
                    if (which < values.length) {
                        setMinFps(values[which]);
                        return;
                    }
                    android.widget.EditText input = new android.widget.EditText(this);
                    input.setInputType(android.text.InputType.TYPE_CLASS_NUMBER);
                    input.setText(String.valueOf(minFps));
                    new android.app.AlertDialog.Builder(this)
                            .setTitle("Minimum frames per second (0 to " + MAX_MIN_FPS + ")")
                            .setView(input)
                            .setPositiveButton("Apply", (inner, button) -> {
                                try {
                                    int value = Integer.parseInt(input.getText().toString().trim());
                                    if (value < 0 || value > MAX_MIN_FPS) throw new NumberFormatException();
                                    setMinFps(value);
                                } catch (NumberFormatException ex) {
                                    Toast.makeText(this, "Enter a whole number from 0 to " + MAX_MIN_FPS + ".", Toast.LENGTH_SHORT).show();
                                }
                            })
                            .setNegativeButton("Cancel", null)
                            .show();
                })
                .show();
    }

    private void setMinFps(int value) {
        minFps = value;
        minFpsButton.setText(minFpsLabel(value));
        getSharedPreferences("screen_viewer", MODE_PRIVATE).edit().putInt(minFpsPreferenceKey(), value).apply();
        try {
            sendCommand(new JSONObject().put("cmd", "quality").put("min_fps", value), (ok, result, error) -> {
                if (!ok) Toast.makeText(this, describeError(error), Toast.LENGTH_SHORT).show();
            });
        } catch (Exception ex) {
            Toast.makeText(this, ex.getMessage(), Toast.LENGTH_SHORT).show();
        }
    }

    private void sendSecureAttention() {
        if (!requireControl()) return;
        try {
            sendCommand(new JSONObject().put("cmd", "sas"), (ok, result, error) -> Toast.makeText(this,
                    ok ? "Ctrl+Alt+Del sent." : describeError(error), ok ? Toast.LENGTH_SHORT : Toast.LENGTH_LONG).show());
        } catch (Exception ex) {
            Toast.makeText(this, ex.getMessage(), Toast.LENGTH_SHORT).show();
        }
    }

    // ---- Clipboard sync -----------------------------------------------------------------

    private void showClipboardMenu(View anchor) {
        if (phase != Phase.LIVE) {
            Toast.makeText(this, "Clipboard sync needs the live view: " + controlUnavailableReason() + ".", Toast.LENGTH_LONG).show();
            return;
        }
        PopupMenu menu = new PopupMenu(this, anchor);
        boolean canSync = controlActive && clipboardCapable;
        String reason = "";
        if (!clipboardCapable) {
            reason = " (the Work PC's DeskFerry cannot sync the clipboard; upgrade it)";
        } else if (!controlActive) {
            reason = controlAllowed ? " (take control first)" : " (" + controlUnavailableReason() + ")";
        }
        MenuItem sync = menu.getMenu().add(0, 1, 0, "Sync clipboard: copies go both ways while you are in control" + reason);
        sync.setCheckable(true);
        sync.setChecked(clipboardSyncOn);
        sync.setEnabled(canSync);
        menu.setOnMenuItemClickListener(item -> {
            if (item.getItemId() == 1) setClipboardSync(!clipboardSyncOn);
            return true;
        });
        menu.show();
    }

    /** Main thread: saves the Sync clipboard setting and tells the Work PC. */
    private void setClipboardSync(boolean enable) {
        clipboardSyncOn = enable;
        clipboardSyncWanted = enable;
        HomePrefs.saveClipboardSync(this, enable);
        saveToggle(TOGGLE_CLIPBOARD_SYNC, enable);
        if (enable) {
            // Only copies made from now on are sent.
            noteClipboardBaseline();
        } else {
            outgoingTicket.incrementAndGet();
            clipboardNotice = null;
        }
        Toast.makeText(this, enable
                ? "Clipboard sync is on: what you copy here or on the Work PC goes to the other while you are in control."
                : "Clipboard sync is off.", Toast.LENGTH_SHORT).show();
        ClipboardLink link = clipboardLink;
        ClipboardChannel channel = link == null ? null : link.channel();
        if (channel != null) {
            Thread sender = new Thread(() -> {
                try {
                    channel.setSync(enable);
                } catch (IOException ex) {
                    Log.w(LOG_TAG, "clipboard sync setting not sent: " + ex.getMessage());
                }
            }, "DeskFerryClipboardSetting");
            sender.setDaemon(true);
            sender.start();
        }
        updateControls();
        refreshStatusLine();
    }

    /** A clipboard_token from the hello: 32 hex digits. */
    static boolean validClipboardToken(String token) {
        if (token == null || token.length() != 32) return false;
        for (int i = 0; i < token.length(); i++) {
            if (Character.digit(token.charAt(i), 16) < 0) return false;
        }
        return true;
    }

    /** Main thread: opens the clipboard channel for a session that offers it. */
    private void startClipboardLink(Session started, String token) {
        stopClipboardLink();
        byte[] psk = ScreenKeys.decodeScreenKey(screenKey);
        if (psk == null) return;
        clipboardLink = new ClipboardLink(started, token, psk);
        clipboardLink.start();
    }

    /** Main thread: closes the clipboard channel and stops any copy being sent. */
    private void stopClipboardLink() {
        ClipboardLink link = clipboardLink;
        clipboardLink = null;
        clipboardChannelOpen = false;
        outgoingTicket.incrementAndGet();
        if (link != null) link.close();
    }

    /** Deletes clipboard files a previous viewer left in the cache, off the main thread. */
    private void deleteStaleClipboardCopies() {
        File root = ClipboardFileProvider.root(this);
        File spool = new File(getCacheDir(), CLIPBOARD_SEND_DIR);
        long before = ClipboardAssembly.nextFolderNumber();
        long startedAt = System.currentTimeMillis();
        Thread cleaner = new Thread(() -> {
            ClipboardAssembly.deleteStale(root, before);
            File[] old = spool.listFiles();
            if (old != null) {
                for (File entry : old) if (entry.lastModified() < startedAt) ClipboardAssembly.deleteTree(entry);
            }
        }, "DeskFerryClipboardCleanup");
        cleaner.setDaemon(true);
        cleaner.start();
    }

    /** Image types the viewer's keyboard field accepts from keyboards. */
    static final String[] KEYBOARD_IMAGE_TYPES = {"image/png", "image/jpeg", "image/gif", "image/webp", "image/*"};

    /** Whether a keyboard's pasted content is an image the viewer can send. */
    static boolean isKeyboardImage(String mime) {
        return mime != null && mime.toLowerCase(java.util.Locale.ROOT).startsWith("image/");
    }

    /** Set while an image pasted from the keyboard is on its way: once it is on the Work PC's clipboard, Ctrl+V pastes it. */
    private volatile long keyboardPasteTicket;

    /**
     * Main thread: sends an image the keyboard pasted to the Work PC's clipboard as a picture, then
     * pastes it there with Ctrl+V. release ends the keyboard's grant to read the image.
     */
    private boolean pasteKeyboardImage(Uri uri, String mime, Runnable release) {
        ClipboardLink link = clipboardLink;
        String reason = null;
        if (phase != Phase.LIVE || !controlActive) reason = "take control first";
        else if (!clipboardCapable) reason = "the Work PC's DeskFerry cannot receive clipboard copies; upgrade it";
        else if (link == null || !clipboardChannelOpen) reason = "the clipboard channel is not open";
        if (reason != null) {
            release.run();
            showClipboardNotice("Cannot paste the image on the Work PC: " + reason + ".", AUDIO_NOTICE_MS);
            return true;
        }
        long ticket = outgoingTicket.incrementAndGet();
        keyboardPasteTicket = ticket;
        clipboardSender.execute(() -> {
            try {
                byte[] png = keyboardImagePng(uri, mime);
                ClipboardChannel channel = link.channel();
                if (channel == null) throw new IOException("the clipboard channel is not open");
                ClipboardChannel.Outgoing copy = new ClipboardChannel.Outgoing();
                copy.items.add(new ClipboardChannel.Outgoing.Item(ClipboardAssembly.PNG, png));
                Log.i(LOG_TAG, "keyboard image: sending " + png.length + " bytes");
                channel.send(copy, () -> outgoingTicket.get() == ticket);
            } catch (IOException | RuntimeException ex) {
                if (keyboardPasteTicket == ticket) keyboardPasteTicket = 0;
                mainHandler.post(() -> showClipboardNotice("Could not paste the image on the Work PC: " + ex.getMessage() + ".", AUDIO_NOTICE_MS));
            } finally {
                release.run();
            }
        });
        return true;
    }

    /** Sender thread: the keyboard's image as PNG (PNGs as they are; other images re-encoded). */
    private byte[] keyboardImagePng(Uri uri, String mime) throws IOException {
        android.content.ContentResolver resolver = getContentResolver();
        java.io.ByteArrayOutputStream raw = new java.io.ByteArrayOutputStream();
        try (InputStream in = resolver.openInputStream(uri)) {
            if (in == null) throw new IOException("cannot open the image");
            byte[] buffer = new byte[64 << 10];
            for (int n; (n = in.read(buffer)) > 0; ) raw.write(buffer, 0, n);
        }
        byte[] data = raw.toByteArray();
        if (ClipboardAssembly.PNG.equals(mime)) return data;
        android.graphics.Bitmap bitmap = android.graphics.BitmapFactory.decodeByteArray(data, 0, data.length);
        if (bitmap == null) throw new IOException("the image cannot be read");
        java.io.ByteArrayOutputStream png = new java.io.ByteArrayOutputStream(data.length * 2);
        bitmap.compress(android.graphics.Bitmap.CompressFormat.PNG, 100, png);
        bitmap.recycle();
        return png.toByteArray();
    }

    /** Main thread: remembers the Android clipboard as it is, so only later copies are sent. */
    private void noteClipboardBaseline() {
        if (!hasWindowFocus()) return; // Android only lets the focused app read the clipboard
        try {
            ClipboardManager clipboard = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
            ClipData clip = clipboard == null ? null : clipboard.getPrimaryClip();
            if (clip != null) lastClipDigest = clipDigest(clip);
        } catch (RuntimeException ex) {
            Log.w(LOG_TAG, "clipboard read failed: " + ex);
        }
    }

    /**
     * Main thread: sends the Android clipboard to the Work PC when it holds a new copy and sync
     * applies (live, in control, sync on, channel open, this window focused). Runs on clipboard
     * changes, when the window regains focus (a copy made in another app) and when the channel opens.
     */
    private void checkAndroidClipboard() {
        if (phase != Phase.LIVE || !controlActive || !clipboardSyncOn || !clipboardChannelOpen || !hasWindowFocus()) return;
        ClipboardLink link = clipboardLink;
        if (link == null) return;
        ClipData clip;
        try {
            ClipboardManager clipboard = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
            clip = clipboard == null ? null : clipboard.getPrimaryClip();
        } catch (RuntimeException ex) {
            Log.w(LOG_TAG, "clipboard read failed: " + ex);
            return;
        }
        if (clip == null || clip.getItemCount() == 0) return;
        String digest = clipDigest(clip);
        // The copy this viewer just set itself, or the one it last sent: nothing new.
        if (digest.equals(lastClipDigest)) return;
        lastClipDigest = digest;
        long ticket = outgoingTicket.incrementAndGet();
        clipboardSender.execute(() -> sendAndroidCopy(link, clip, ticket));
    }

    /** Identifies a clip by its text, HTML and URIs (not the files' contents). */
    static String clipDigest(ClipData clip) {
        try {
            MessageDigest digest = MessageDigest.getInstance("SHA-256");
            for (int i = 0; i < clip.getItemCount(); i++) {
                ClipData.Item item = clip.getItemAt(i);
                CharSequence text = item.getText();
                String html = item.getHtmlText();
                Uri uri = item.getUri();
                digest.update(("T" + (text == null ? "" : text) + "\u0000H" + (html == null ? "" : html)
                        + "\u0000U" + (uri == null ? "" : uri) + "\u0001").getBytes(StandardCharsets.UTF_8));
            }
            return ScreenKeys.base64Url(digest.digest());
        } catch (Exception ex) {
            return "";
        }
    }

    /** Sender thread: reads an Android copy and streams it to the Work PC, unless a newer copy came first. */
    private void sendAndroidCopy(ClipboardLink link, ClipData clip, long ticket) {
        if (outgoingTicket.get() != ticket) return;
        File spool = new File(new File(getCacheDir(), CLIPBOARD_SEND_DIR), Long.toString(SystemClock.elapsedRealtimeNanos()));
        ClipboardChannel.Outgoing copy;
        try {
            copy = readAndroidCopy(clip, spool, () -> outgoingTicket.get() == ticket);
        } catch (IOException ex) {
            ClipboardAssembly.deleteTree(spool);
            mainHandler.post(() -> showClipboardNotice("Could not read the Android clipboard: " + ex.getMessage() + ".", AUDIO_NOTICE_MS));
            return;
        }
        try {
            if (copy == null || copy.isEmpty() || outgoingTicket.get() != ticket) return;
            String summary = copy.summary();
            ClipboardChannel channel = link.channel();
            if (channel == null) {
                mainHandler.post(() -> showClipboardNotice("Could not send " + summary
                        + " to the Work PC: the clipboard channel is not open.", AUDIO_NOTICE_MS));
                return;
            }
            Log.i(LOG_TAG, "clipboard sync: sending " + summary);
            channel.send(copy, () -> outgoingTicket.get() == ticket);
        } catch (IOException ex) {
            if (outgoingTicket.get() == ticket) {
                String summary = copy.summary();
                mainHandler.post(() -> showClipboardNotice("Could not send " + summary + " to the Work PC: "
                        + ex.getMessage() + ".", AUDIO_NOTICE_MS));
            }
        } finally {
            ClipboardAssembly.deleteTree(spool);
        }
    }

    /**
     * Sender thread: turns an Android clip into a copy to send: its first text and HTML, and each
     * content URI as a file named after its display name (a lone PNG also as an image/png item).
     * Content whose size the provider does not report is spooled into {@code spool} first.
     */
    private ClipboardChannel.Outgoing readAndroidCopy(ClipData clip, File spool, java.util.function.BooleanSupplier current)
            throws IOException {
        ClipboardChannel.Outgoing copy = new ClipboardChannel.Outgoing();
        String text = null;
        String html = null;
        ArrayList<Uri> uris = new ArrayList<>();
        for (int i = 0; i < clip.getItemCount(); i++) {
            ClipData.Item item = clip.getItemAt(i);
            if (item.getUri() != null && "content".equals(item.getUri().getScheme())) {
                uris.add(item.getUri());
                continue;
            }
            if (text == null && item.getText() != null) text = item.getText().toString();
            if (html == null && item.getHtmlText() != null) html = item.getHtmlText();
        }
        if (text == null && html != null) text = plainTextOf(html);
        if (text != null) copy.items.add(new ClipboardChannel.Outgoing.Item(ClipboardAssembly.TEXT, text.getBytes(StandardCharsets.UTF_8)));
        if (html != null) copy.items.add(new ClipboardChannel.Outgoing.Item(ClipboardAssembly.HTML, html.getBytes(StandardCharsets.UTF_8)));
        android.content.ContentResolver resolver = getContentResolver();
        java.util.HashSet<String> taken = new java.util.HashSet<>();
        for (Uri uri : uris) {
            if (!current.getAsBoolean()) return null;
            String mime = resolver.getType(uri);
            String name = null;
            long size = -1;
            try (android.database.Cursor cursor = resolver.query(uri,
                    new String[]{android.provider.OpenableColumns.DISPLAY_NAME, android.provider.OpenableColumns.SIZE}, null, null, null)) {
                if (cursor != null && cursor.moveToFirst()) {
                    int nameColumn = cursor.getColumnIndex(android.provider.OpenableColumns.DISPLAY_NAME);
                    int sizeColumn = cursor.getColumnIndex(android.provider.OpenableColumns.SIZE);
                    if (nameColumn >= 0 && !cursor.isNull(nameColumn)) name = cursor.getString(nameColumn);
                    if (sizeColumn >= 0 && !cursor.isNull(sizeColumn)) size = cursor.getLong(sizeColumn);
                }
            } catch (RuntimeException ex) {
                Log.w(LOG_TAG, "clipboard item query failed: " + ex);
            }
            if (size < 0) {
                try (android.content.res.AssetFileDescriptor descriptor = resolver.openAssetFileDescriptor(uri, "r")) {
                    if (descriptor != null) size = descriptor.getLength();
                } catch (IOException | RuntimeException ex) {
                    Log.w(LOG_TAG, "clipboard item size unknown: " + ex);
                }
            }
            String fallback = "file" + extensionFor(mime);
            String path = ClipboardAssembly.uniqueName(ClipboardAssembly.safeFileName(name, fallback), taken);
            ClipboardChannel.Outgoing.Opener opener;
            if (size >= 0) {
                opener = () -> {
                    InputStream in = resolver.openInputStream(uri);
                    if (in == null) throw new IOException("cannot open " + path);
                    return in;
                };
            } else {
                // Unknown length: spool it so the announced size is exact.
                File spooled = new File(spool, Integer.toString(taken.size()));
                if (!spool.isDirectory() && !spool.mkdirs()) throw new IOException("cannot create the clipboard spool folder");
                try (InputStream in = resolver.openInputStream(uri); FileOutputStream out = new FileOutputStream(spooled)) {
                    if (in == null) throw new IOException("cannot open " + path);
                    byte[] buffer = new byte[64 << 10];
                    for (int n; (n = in.read(buffer)) > 0; ) {
                        if (!current.getAsBoolean()) return null;
                        out.write(buffer, 0, n);
                    }
                }
                size = spooled.length();
                opener = () -> new java.io.FileInputStream(spooled);
            }
            if (uris.size() == 1 && ClipboardAssembly.PNG.equals(mime) && size <= CLIPBOARD_IMAGE_ITEM_MAX) {
                // A lone screenshot or picture also pastes as an image in Work PC apps.
                try (InputStream in = opener.open()) {
                    java.io.ByteArrayOutputStream png = new java.io.ByteArrayOutputStream((int) size);
                    byte[] buffer = new byte[64 << 10];
                    for (int n; (n = in.read(buffer)) > 0; ) png.write(buffer, 0, n);
                    copy.items.add(new ClipboardChannel.Outgoing.Item(ClipboardAssembly.PNG, png.toByteArray()));
                } catch (IOException | RuntimeException ex) {
                    Log.w(LOG_TAG, "clipboard image read failed: " + ex);
                }
            }
            copy.files.add(new ClipboardChannel.Outgoing.File(path, false, size, opener));
        }
        return copy;
    }

    /** A file extension for a MIME type, with its dot, or "". */
    private static String extensionFor(String mime) {
        if (mime == null) return "";
        String ext = android.webkit.MimeTypeMap.getSingleton().getExtensionFromMimeType(mime);
        return ext == null || ext.isEmpty() ? "" : "." + ext;
    }

    /**
     * Main thread: puts a copy from the Work PC on the Android clipboard (text and HTML first,
     * then the image and files as content URIs) and says what was copied.
     */
    private void applyClipboardCopy(ClipboardLink from, ClipboardAssembly.Copy copy) {
        if (from != clipboardLink || !clipboardSyncOn) return;
        String plain = copy.text;
        if (copy.html != null && plain == null) plain = plainTextOf(copy.html);
        ArrayList<ClipData.Item> uriItems = new ArrayList<>();
        LinkedHashSet<String> uriMimes = new LinkedHashSet<>();
        try {
            if (copy.image != null) {
                uriItems.add(new ClipData.Item(ClipboardFileProvider.uriFor(this, copy.image)));
                uriMimes.add(ClipboardAssembly.PNG);
            }
            for (ClipboardAssembly.Entry entry : copy.files) {
                if (entry.dir) continue;
                uriItems.add(new ClipData.Item(ClipboardFileProvider.uriFor(this, entry.file)));
                uriMimes.add(ClipboardFileProvider.mimeType(entry.file.getName()));
            }
        } catch (IOException ex) {
            copy.failure = ex.getMessage();
            showClipboardNotice(ClipboardAssembly.statusText(copy), AUDIO_NOTICE_MS);
            return;
        }
        ClipboardManager clipboard = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
        if (clipboard == null) {
            copy.failure = "this device has no clipboard";
        } else if (plain != null || !uriItems.isEmpty()) {
            // Android's clipboard travels through Binder (about 1 MB); when it refuses the whole
            // copy, try without the formatting, then without the text.
            ArrayList<String[]> tries = new ArrayList<>();
            if (plain != null && copy.html != null) tries.add(new String[]{plain, copy.html});
            if (plain != null) tries.add(new String[]{plain, null});
            if (!uriItems.isEmpty()) tries.add(new String[]{null, null});
            RuntimeException refused = null;
            for (String[] attempt : tries) {
                ClipData clip = buildClip(attempt[0], attempt[1], uriItems, uriMimes, copy.sensitive);
                try {
                    clipboard.setPrimaryClip(clip);
                    lastClipDigest = clipDigest(clip);
                    refused = null;
                    if (copy.html != null && attempt[1] == null) {
                        copy.skipped.add("the formatting (too large for the Android clipboard)");
                        copy.html = null;
                    }
                    if (plain != null && attempt[0] == null) {
                        copy.skipped.add("the text (too large for the Android clipboard)");
                        copy.text = null;
                        copy.html = null;
                    }
                    break;
                } catch (RuntimeException ex) {
                    refused = ex;
                }
            }
            if (refused != null) {
                Log.w(LOG_TAG, "clipboard copy refused: " + refused);
                copy.failure = "Android refused it (too large for the Android clipboard)";
            }
        }
        String text = ClipboardAssembly.statusText(copy);
        Log.i(LOG_TAG, "clipboard sync: " + text);
        showClipboardNotice(text, AUDIO_NOTICE_MS);
    }

    private static ClipData buildClip(String plain, String html, List<ClipData.Item> uriItems,
                                      LinkedHashSet<String> uriMimes, boolean sensitive) {
        ArrayList<ClipData.Item> items = new ArrayList<>();
        LinkedHashSet<String> mimes = new LinkedHashSet<>();
        if (html != null) {
            items.add(new ClipData.Item(plain, html));
            mimes.add(ClipDescription.MIMETYPE_TEXT_HTML);
            mimes.add(ClipDescription.MIMETYPE_TEXT_PLAIN);
        } else if (plain != null) {
            items.add(new ClipData.Item(plain));
            mimes.add(ClipDescription.MIMETYPE_TEXT_PLAIN);
        }
        items.addAll(uriItems);
        mimes.addAll(uriMimes);
        ClipDescription description = new ClipDescription("Work PC clipboard", mimes.toArray(new String[0]));
        if (sensitive && Build.VERSION.SDK_INT >= 24) {
            // The Work PC's password manager marked it private: keep it out of previews.
            android.os.PersistableBundle extras = new android.os.PersistableBundle();
            extras.putBoolean("android.content.extra.IS_SENSITIVE", true);
            description.setExtras(extras);
        }
        ClipData clip = new ClipData(description, items.get(0));
        for (int i = 1; i < items.size(); i++) clip.addItem(items.get(i));
        return clip;
    }

    /** Readable text of an HTML document, without its head, styles or scripts. */
    @SuppressWarnings("deprecation")
    private static String plainTextOf(String html) {
        String body = html.replaceAll("(?is)<(head|style|script)\\b.*?</\\1\\s*>", "");
        CharSequence text = Build.VERSION.SDK_INT >= 24
                ? Html.fromHtml(body, Html.FROM_HTML_MODE_LEGACY)
                : Html.fromHtml(body);
        return text.toString().trim();
    }

    /** Main thread: shows a clipboard notice at the start of the status line for {@code durationMs}. */
    private void showClipboardNotice(String text, long durationMs) {
        clipboardNotice = text;
        clipboardNoticeUntil = SystemClock.elapsedRealtime() + durationMs;
        if (phase == Phase.LIVE || phase == Phase.LEGACY) {
            refreshStatusLine();
        } else if (durationMs >= AUDIO_NOTICE_MS) {
            Toast.makeText(this, text, Toast.LENGTH_LONG).show();
        }
    }

    /** Main thread: the clipboard channel finished its handshake. */
    private void onClipboardChannelOpened(ClipboardLink link) {
        if (link != clipboardLink) return;
        clipboardChannelOpen = true;
        Log.i(LOG_TAG, "clipboard channel open");
        updateControls();
        // A copy made here while the channel was down goes now.
        checkAndroidClipboard();
    }

    /** Main thread: the clipboard channel closed; it reopens by itself while the session lasts. */
    private void onClipboardChannelClosed(ClipboardLink link) {
        if (link != clipboardLink) return;
        clipboardChannelOpen = false;
        updateControls();
    }

    /** Main thread: the clipboard channel could not be opened (reported once per streak). */
    private void onClipboardUnavailable(ClipboardLink link, Throwable error) {
        if (link != clipboardLink) return;
        String detail = message(error);
        String text = detail.contains("confirm clipboard")
                ? "Clipboard sync needs a newer DeskFerry relay; the screen is not affected."
                : error instanceof LiveScreenProtocol.PasswordMismatchException
                ? "Clipboard sync failed: " + PASSWORD_MISMATCH_MESSAGE + "."
                : "Clipboard sync is unavailable (" + detail + "); retrying.";
        showClipboardNotice(text, AUDIO_NOTICE_MS);
    }

    /**
     * The session's clipboard channel: a relay connection of its own for the {@code clipboard}
     * service, reopened with a growing delay (2 s to 30 s) while the screen session lasts.
     */
    private final class ClipboardLink implements ClipboardChannel.Listener {
        private final Session session;
        private final String token;
        private final byte[] psk;
        private final Object sleepLock = new Object();
        private volatile boolean closed;
        private volatile ClipboardChannel channel;
        private volatile ResumableRelayStream stream;

        ClipboardLink(Session session, String token, byte[] psk) {
            this.session = session;
            this.token = token;
            this.psk = psk;
        }

        void start() {
            Thread thread = new Thread(this::loop, "DeskFerryClipboard");
            thread.setDaemon(true);
            thread.start();
        }

        /** The open channel, or null. Any thread. */
        ClipboardChannel channel() {
            ClipboardChannel value = channel;
            return value != null && value.isOpen() ? value : null;
        }

        void close() {
            closed = true;
            ClipboardChannel value = channel;
            if (value != null) value.close();
            ResumableRelayStream relay = stream;
            if (relay != null) relay.close();
            synchronized (sleepLock) {
                sleepLock.notifyAll();
            }
        }

        private boolean live() {
            return !closed && session.current();
        }

        private void loop() {
            long delay = 2000;
            boolean reported = false;
            while (live()) {
                long started = SystemClock.elapsedRealtime();
                Exception failure = null;
                try {
                    runOnce();
                } catch (Exception ex) {
                    failure = ex;
                }
                if (!live()) return;
                mainHandler.post(() -> onClipboardChannelClosed(this));
                if (failure != null) {
                    Log.w(LOG_TAG, "clipboard channel failed: " + message(failure));
                    if (!reported) {
                        reported = true;
                        Exception reportedFailure = failure;
                        mainHandler.post(() -> onClipboardUnavailable(this, reportedFailure));
                    }
                }
                if (SystemClock.elapsedRealtime() - started > 60_000) {
                    delay = 2000;
                    reported = false;
                }
                synchronized (sleepLock) {
                    if (closed) return;
                    try {
                        sleepLock.wait(delay);
                    } catch (InterruptedException ex) {
                        return;
                    }
                }
                delay = Math.min(delay * 2, 30_000);
            }
        }

        private void runOnce() throws Exception {
            StreamPipe pipe = new StreamPipe();
            ResumableRelayStream relay = new ResumableRelayStream(relayHost, "clipboard",
                    data -> pipe.write(ByteString.of(data)),
                    termination -> pipe.close(new EOFException("clipboard relay stream ended: " + termination)));
            stream = relay;
            ClipboardChannel created = null;
            try {
                if (closed) return;
                relay.connect();
                ClipboardAssembly receiver = new ClipboardAssembly(ClipboardFileProvider.root(ScreenViewerActivity.this));
                created = new ClipboardChannel(psk, token, pipe, relay::write, receiver, this, SystemClock::elapsedRealtime);
                channel = created;
                if (closed) return;
                created.run(clipboardSyncWanted);
            } finally {
                channel = null;
                if (created != null) created.close();
                relay.close();
                pipe.close();
            }
        }

        @Override
        public void opened() {
            mainHandler.post(() -> onClipboardChannelOpened(this));
        }

        @Override
        public void received(ClipboardAssembly.Copy copy) {
            mainHandler.post(() -> applyClipboardCopy(this, copy));
        }

        @Override
        public void receiveFailed(String summary, String error) {
            mainHandler.post(() -> {
                if (this != clipboardLink) return;
                Log.w(LOG_TAG, "clipboard sync: could not receive " + summary + ": " + error);
                showClipboardNotice("Could not copy " + summary + " from the Work PC: " + error + ".", AUDIO_NOTICE_MS);
            });
        }

        @Override
        public void progress(boolean outgoing, String summary, long done, long total) {
            String text = ClipboardAssembly.progressText(outgoing, summary, done, total);
            mainHandler.post(() -> {
                if (this == clipboardLink) showClipboardNotice(text, CLIPBOARD_PROGRESS_NOTICE_MS);
            });
        }

        @Override
        public void applied(String summary) {
            mainHandler.post(() -> {
                if (this != clipboardLink) return;
                long ticket = keyboardPasteTicket;
                if (ticket != 0 && ticket == outgoingTicket.get()) {
                    // The image the keyboard pasted is on the Work PC's clipboard: paste it there.
                    keyboardPasteTicket = 0;
                    sendKey(0x56, false, true, false);
                    showClipboardNotice("Pasted the image on the Work PC.", AUDIO_NOTICE_MS);
                    return;
                }
                showClipboardNotice("Copied " + summary + " to the Work PC.", AUDIO_NOTICE_MS);
            });
        }

        @Override
        public void failed(String summary, String error) {
            mainHandler.post(() -> {
                if (this != clipboardLink) return;
                Log.w(LOG_TAG, "clipboard sync: the Work PC did not take " + summary + ": " + error);
                showClipboardNotice("Could not copy " + summary + " to the Work PC. " + describeError(error), AUDIO_NOTICE_MS);
            });
        }
    }

    private boolean requireControl() {
        if (controlActive) return true;
        Toast.makeText(this, phase == Phase.LIVE && controlAllowed
                ? "Take control first."
                : "Control is unavailable: " + controlUnavailableReason() + ".", Toast.LENGTH_LONG).show();
        return false;
    }

    static String describeError(String error) {
        String value = error == null ? "" : error.trim();
        int colon = value.indexOf(':');
        String code = colon < 0 ? value : value.substring(0, colon).trim();
        switch (code) {
            case "control_not_allowed": return "Remote control is turned off on the Work PC.";
            case "control_not_enabled": return "Take control first.";
            case "human_active": return "Someone is using the Work PC right now.";
            case "screen_locked": return "The Work PC is locked.";
            case "timeout": return "The Work PC did not answer in time.";
            case "unsupported": return "The Work PC does not support this.";
            default: return value.isEmpty() ? "The Work PC rejected the request." : value;
        }
    }

    // ---- Pointer input ------------------------------------------------------------------

    private static JSONObject event(String type) throws Exception {
        return new JSONObject().put("t", type);
    }

    private static JSONObject move(int[] point) throws Exception {
        return event("move").put("x", point[0]).put("y", point[1]);
    }

    private static JSONObject button(String name, boolean down, int[] point) throws Exception {
        return event("button").put("b", name).put("down", down).put("x", point[0]).put("y", point[1]);
    }

    private final class PointerInput implements ZoomImageView.RemoteInput {
        @Override public boolean controlling() {
            return controlActive && current != null;
        }

        @Override public void onTap(float x, float y) {
            int[] point = imageView.toFramebuffer(x, y);
            if (point == null) return;
            long now = SystemClock.uptimeMillis();
            float slop = ViewConfiguration.get(ScreenViewerActivity.this).getScaledDoubleTapSlop();
            if (lastTapPoint != null && now - lastTapAt <= ViewConfiguration.getDoubleTapTimeout()
                    && Math.hypot(x - lastTapViewX, y - lastTapViewY) <= slop) {
                point = lastTapPoint; // Same spot so Windows sees a double click.
            }
            lastTapAt = now;
            lastTapViewX = x;
            lastTapViewY = y;
            lastTapPoint = point;
            click("left", point);
        }

        @Override public void onRightClick(float x, float y) {
            int[] point = imageView.toFramebuffer(x, y);
            if (point != null) click("right", point);
            lastTapPoint = null;
        }

        @Override public void onPointer(float x, float y) {
            int[] point = imageView.toFramebuffer(x, y);
            if (point == null) return;
            imageView.showTouch(point[0], point[1]);
            try {
                sendInput(move(point));
            } catch (Exception ignored) {
            }
        }

        @Override public void onDragStart(float x, float y) {
            int[] point = imageView.toFramebuffer(x, y);
            if (point == null) return;
            try {
                sendInput(move(point), button("left", true, point));
            } catch (Exception ignored) {
            }
        }

        @Override public void onDragMove(float x, float y) {
            int[] point = imageView.toFramebuffer(x, y);
            if (point == null) return;
            try {
                sendInput(move(point));
            } catch (Exception ignored) {
            }
        }

        @Override public void onDragEnd(float x, float y) {
            int[] point = imageView.toFramebuffer(x, y);
            if (point == null) return;
            try {
                sendInput(move(point), button("left", false, point));
            } catch (Exception ignored) {
            }
        }

        @Override public void onScroll(float x, float y, float dx, float dy) {
            int[] point = imageView.toFramebuffer(x, y);
            if (point == null) return;
            float notchPx = dp(32);
            // Natural scrolling: moving the fingers down scrolls the content up (positive dy).
            scrollRemainderY += dy / notchPx * 120f;
            scrollRemainderX -= dx / notchPx * 120f;
            int wheelY = (int) scrollRemainderY;
            int wheelX = (int) scrollRemainderX;
            if (Math.abs(wheelY) < 30 && Math.abs(wheelX) < 30) return;
            scrollRemainderY -= wheelY;
            scrollRemainderX -= wheelX;
            try {
                JSONObject wheel = event("wheel").put("x", point[0]).put("y", point[1]);
                if (wheelX != 0) wheel.put("dx", wheelX);
                if (wheelY != 0) wheel.put("dy", wheelY);
                sendInput(wheel);
            } catch (Exception ignored) {
            }
        }

        @Override public void onScrollEnd() {
            scrollRemainderX = 0;
            scrollRemainderY = 0;
        }

        private void click(String name, int[] point) {
            imageView.showTouch(point[0], point[1]);
            try {
                sendInput(move(point), button(name, true, point), button(name, false, point));
            } catch (Exception ignored) {
            }
        }
    }

    // ---- Keyboard -----------------------------------------------------------------------

    private void toggleKeyboard() {
        if (!keyboardMode && !requireControl()) return;
        setKeyboardMode(!keyboardMode);
        saveToggle(TOGGLE_KEYBOARD, keyboardMode);
    }

    private void setKeyboardMode(boolean enabled) {
        keyboardMode = enabled;
        if (extraKeysScroll != null) extraKeysScroll.setVisibility(enabled ? View.VISIBLE : View.GONE);
        InputMethodManager imm = (InputMethodManager) getSystemService(Context.INPUT_METHOD_SERVICE);
        if (keyCapture != null && imm != null) {
            if (enabled) {
                keyCapture.setFocusableInTouchMode(true);
                keyCapture.requestFocus();
                imm.restartInput(keyCapture);
                imm.showSoftInput(keyCapture, InputMethodManager.SHOW_IMPLICIT);
                // Also after the keyboard's animation, in case the view did not resize.
                followCaretSoon(450);
            } else {
                imm.hideSoftInputFromWindow(keyCapture.getWindowToken(), 0);
                keyCapture.clearFocus();
            }
        }
        if (!enabled) {
            stickyCtrl = stickyAlt = stickyWin = false;
            updateModifierKeys();
        }
        updateControls();
    }

    /** Sends one key press, wrapped in any sticky or held modifiers. */
    private void sendKey(int vk, boolean extended) {
        sendKey(vk, extended, false, false);
    }

    private void sendKey(int vk, boolean extended, boolean heldCtrl, boolean heldAlt) {
        if (!requireControl()) return;
        try {
            ArrayList<JSONObject> events = new ArrayList<>();
            List<int[]> modifiers = activeModifiers(heldCtrl, heldAlt);
            for (int[] modifier : modifiers) events.add(key(modifier[0], modifier[1] != 0, true));
            events.add(key(vk, extended, true));
            events.add(key(vk, extended, false));
            for (int i = modifiers.size() - 1; i >= 0; i--) events.add(key(modifiers.get(i)[0], modifiers.get(i)[1] != 0, false));
            sendInput(events.toArray(new JSONObject[0]));
        } catch (Exception ex) {
            Log.w(LOG_TAG, "key failed: " + ex.getMessage());
        }
        clearStickyModifiers();
        if (keyboardMode) followCaretSoon(600);
    }

    /** Sends typed text; with modifiers active the first character becomes a key chord. */
    private void sendText(String text, boolean heldCtrl, boolean heldAlt) {
        if (text == null || text.isEmpty() || !requireControl()) return;
        if (keyboardMode) followCaretSoon(800);
        try {
            StringBuilder plain = new StringBuilder();
            int index = 0;
            while (index < text.length()) {
                int codePoint = text.codePointAt(index);
                index += Character.charCount(codePoint);
                if (codePoint == '\n') {
                    flushText(plain);
                    sendKey(VK_RETURN, false, heldCtrl, heldAlt);
                    continue;
                }
                List<int[]> modifiers = activeModifiers(heldCtrl, heldAlt);
                if (!modifiers.isEmpty()) {
                    flushText(plain);
                    ArrayList<JSONObject> events = new ArrayList<>();
                    for (int[] modifier : modifiers) events.add(key(modifier[0], modifier[1] != 0, true));
                    String c = new String(Character.toChars(codePoint));
                    events.add(event("char_key").put("c", c).put("down", true));
                    events.add(event("char_key").put("c", c).put("down", false));
                    for (int i = modifiers.size() - 1; i >= 0; i--) events.add(key(modifiers.get(i)[0], modifiers.get(i)[1] != 0, false));
                    sendInput(events.toArray(new JSONObject[0]));
                    clearStickyModifiers();
                } else {
                    plain.appendCodePoint(codePoint);
                }
            }
            flushText(plain);
        } catch (Exception ex) {
            Log.w(LOG_TAG, "text failed: " + ex.getMessage());
        }
    }

    private void flushText(StringBuilder plain) throws Exception {
        if (plain.length() == 0) return;
        sendInput(event("text").put("s", plain.toString()));
        plain.setLength(0);
    }

    private List<int[]> activeModifiers(boolean heldCtrl, boolean heldAlt) {
        ArrayList<int[]> modifiers = new ArrayList<>();
        if (stickyCtrl || heldCtrl) modifiers.add(new int[]{VK_CONTROL, 0});
        if (stickyAlt || heldAlt) modifiers.add(new int[]{VK_MENU, 0});
        if (stickyWin) modifiers.add(new int[]{VK_LWIN, 1});
        return modifiers;
    }

    private void clearStickyModifiers() {
        if (!stickyCtrl && !stickyAlt && !stickyWin) return;
        stickyCtrl = stickyAlt = stickyWin = false;
        updateModifierKeys();
    }

    private static JSONObject key(int vk, boolean extended, boolean down) throws Exception {
        JSONObject key = event("key").put("vk", vk).put("down", down);
        if (extended) key.put("ext", true);
        return key;
    }

    /** Maps an Android key code to {Windows virtual-key code, extended flag}, or null. */
    static int[] windowsVirtualKey(int keyCode) {
        switch (keyCode) {
            case KeyEvent.KEYCODE_DEL: return new int[]{VK_BACK, 0};
            case KeyEvent.KEYCODE_FORWARD_DEL: return new int[]{VK_DELETE, 1};
            case KeyEvent.KEYCODE_ENTER:
            case KeyEvent.KEYCODE_NUMPAD_ENTER: return new int[]{VK_RETURN, 0};
            case KeyEvent.KEYCODE_TAB: return new int[]{VK_TAB, 0};
            case KeyEvent.KEYCODE_ESCAPE: return new int[]{VK_ESCAPE, 0};
            case KeyEvent.KEYCODE_DPAD_LEFT: return new int[]{VK_LEFT, 1};
            case KeyEvent.KEYCODE_DPAD_UP: return new int[]{VK_UP, 1};
            case KeyEvent.KEYCODE_DPAD_RIGHT: return new int[]{VK_RIGHT, 1};
            case KeyEvent.KEYCODE_DPAD_DOWN: return new int[]{VK_DOWN, 1};
            case KeyEvent.KEYCODE_MOVE_HOME: return new int[]{VK_HOME, 1};
            case KeyEvent.KEYCODE_MOVE_END: return new int[]{VK_END, 1};
            case KeyEvent.KEYCODE_PAGE_UP: return new int[]{VK_PRIOR, 1};
            case KeyEvent.KEYCODE_PAGE_DOWN: return new int[]{VK_NEXT, 1};
            case KeyEvent.KEYCODE_INSERT: return new int[]{VK_INSERT, 1};
            default:
                if (keyCode >= KeyEvent.KEYCODE_F1 && keyCode <= KeyEvent.KEYCODE_F12) {
                    return new int[]{VK_F1 + keyCode - KeyEvent.KEYCODE_F1, 0};
                }
                return null;
        }
    }

    /** Main thread: handles a key from the soft keyboard or a hardware keyboard. */
    private boolean handleKeyDown(int keyCode, KeyEvent event) {
        if (!controlActive) return false;
        int[] vk = windowsVirtualKey(keyCode);
        boolean ctrl = event != null && event.isCtrlPressed();
        boolean alt = event != null && event.isAltPressed();
        if (vk != null) {
            sendKey(vk[0], vk[1] != 0, ctrl, alt);
            return true;
        }
        if (event != null) {
            int unicode = event.getUnicodeChar(event.getMetaState() & ~(KeyEvent.META_CTRL_MASK | KeyEvent.META_ALT_MASK));
            if (unicode > 0) {
                sendText(new String(Character.toChars(unicode)), ctrl, alt);
                return true;
            }
        }
        return false;
    }

    /** Invisible focus target whose input connection forwards typing to the Work PC. */
    private final class KeyCaptureView extends View {
        KeyCaptureView(Context context) {
            super(context);
            setFocusable(true);
            setFocusableInTouchMode(true);
            setAlpha(0f);
        }

        @Override public boolean onCheckIsTextEditor() {
            return true;
        }

        @Override public InputConnection onCreateInputConnection(EditorInfo outAttrs) {
            outAttrs.inputType = InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD
                    | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS;
            outAttrs.imeOptions = EditorInfo.IME_FLAG_NO_EXTRACT_UI | EditorInfo.IME_FLAG_NO_FULLSCREEN
                    | EditorInfo.IME_ACTION_NONE;
            // Keyboards may paste images (their clipboard, stickers): accept them, so they go to the
            // Work PC instead of "does not support image pasting here".
            if (Build.VERSION.SDK_INT >= 25) outAttrs.contentMimeTypes = KEYBOARD_IMAGE_TYPES.clone();
            return new RemoteInputConnection(this);
        }

        @Override public boolean onKeyDown(int keyCode, KeyEvent event) {
            return handleKeyDown(keyCode, event) || super.onKeyDown(keyCode, event);
        }

        @Override public boolean onKeyUp(int keyCode, KeyEvent event) {
            return (controlActive && (windowsVirtualKey(keyCode) != null || event.getUnicodeChar() > 0))
                    || super.onKeyUp(keyCode, event);
        }
    }

    /**
     * Forwards IME edits as remote typing. Composing text is mirrored on the Work PC as it changes,
     * erasing with Backspace where the IME revises it, so commit only sends what is new.
     */
    private final class RemoteInputConnection extends BaseInputConnection {
        private String composing = "";

        RemoteInputConnection(View view) {
            super(view, false);
        }

        @android.annotation.TargetApi(25)
        @Override public boolean commitContent(android.view.inputmethod.InputContentInfo info, int flags, android.os.Bundle opts) {
            if (info == null || info.getDescription() == null || info.getDescription().getMimeTypeCount() == 0) return false;
            String mime = info.getDescription().getMimeType(0);
            if (!isKeyboardImage(mime)) return false;
            if ((flags & android.view.inputmethod.InputConnection.INPUT_CONTENT_GRANT_READ_URI_PERMISSION) != 0) {
                try {
                    info.requestPermission();
                } catch (RuntimeException ex) {
                    Log.w(LOG_TAG, "keyboard image permission failed: " + ex);
                    return false;
                }
            }
            return pasteKeyboardImage(info.getContentUri(), mime, info::releasePermission);
        }

        @Override public boolean commitText(CharSequence text, int newCursorPosition) {
            replaceComposing(text == null ? "" : text.toString());
            composing = "";
            return true;
        }

        @Override public boolean setComposingText(CharSequence text, int newCursorPosition) {
            replaceComposing(text == null ? "" : text.toString());
            return true;
        }

        @Override public boolean finishComposingText() {
            composing = "";
            return true;
        }

        @Override public boolean deleteSurroundingText(int beforeLength, int afterLength) {
            for (int i = 0; i < beforeLength; i++) sendKey(VK_BACK, false);
            for (int i = 0; i < afterLength; i++) sendKey(VK_DELETE, true);
            return true;
        }

        @Override public boolean sendKeyEvent(KeyEvent event) {
            if (event.getAction() == KeyEvent.ACTION_DOWN) handleKeyDown(event.getKeyCode(), event);
            return true;
        }

        @Override public boolean performEditorAction(int actionCode) {
            sendKey(VK_RETURN, false);
            return true;
        }

        private void replaceComposing(String next) {
            int common = 0;
            int limit = Math.min(composing.length(), next.length());
            while (common < limit && composing.charAt(common) == next.charAt(common)) common++;
            int erase = composing.codePointCount(common, composing.length());
            for (int i = 0; i < erase; i++) sendKey(VK_BACK, false);
            if (common < next.length()) sendText(next.substring(common), false, false);
            composing = next;
        }
    }

    // ---- Misc ---------------------------------------------------------------------------

    private void toggleFullscreen() {
        setFullscreen(!fullscreen);
        saveToggle(TOGGLE_FULLSCREEN, fullscreen);
    }

    private void setFullscreen(boolean on) {
        fullscreen = on;
        getWindow().getDecorView().setSystemUiVisibility(fullscreen
                ? View.SYSTEM_UI_FLAG_FULLSCREEN | View.SYSTEM_UI_FLAG_HIDE_NAVIGATION | View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY
                : View.SYSTEM_UI_FLAG_VISIBLE);
        if (fullscreenButton != null) {
            fullscreenButton.setImageResource(fullscreen ? R.drawable.ic_df_fullscreen_exit : R.drawable.ic_df_fullscreen);
            fullscreenButton.setContentDescription(fullscreen ? "Exit full screen" : "Full screen");
        }
    }

    static final String TOGGLE_SCREENSHOT_TO_CLIPBOARD = "screenshot_to_clipboard";
    private ImageButton cameraButton;

    private boolean screenshotToClipboard() {
        return savedToggle(TOGGLE_SCREENSHOT_TO_CLIPBOARD);
    }

    /** Main thread: the camera button; a screenshot where screenshots go. */
    private void takeScreenshot() {
        if (screenshotToClipboard()) copyScreenshot(); else savePNG();
    }

    private void showScreenshotChoice() {
        if (cameraButton == null) return;
        cameraButton.setContentDescription(screenshotToClipboard() ? "Copy screenshot" : "Save screenshot as PNG");
    }

    /** Main thread: chooses where screenshots go; choosing also takes one there. */
    private void showScreenshotMenu(View anchor) {
        PopupMenu menu = new PopupMenu(this, anchor);
        boolean toClipboard = screenshotToClipboard();
        menu.getMenu().add(0, 1, 0, "Copy to clipboard").setCheckable(true).setChecked(toClipboard);
        menu.getMenu().add(0, 2, 1, "Save as PNG").setCheckable(true).setChecked(!toClipboard);
        menu.getMenu().setGroupCheckable(0, true, true);
        menu.setOnMenuItemClickListener(item -> {
            saveToggle(TOGGLE_SCREENSHOT_TO_CLIPBOARD, item.getItemId() == 1);
            showScreenshotChoice();
            takeScreenshot();
            return true;
        });
        menu.show();
    }

    /**
     * Main thread: puts the Work PC's current screen on the Android clipboard as a PNG image.
     * It is noted as the clipboard's current copy, so clipboard sync does not send it back to
     * the Work PC.
     */
    private void copyScreenshot() {
        if (current == null) {
            Toast.makeText(this, "Wait for the screen to appear before copying.", Toast.LENGTH_SHORT).show();
            return;
        }
        Bitmap bitmap = current.copy(Bitmap.Config.ARGB_8888, false);
        if (bitmap == null) {
            Toast.makeText(this, "Could not copy the screenshot.", Toast.LENGTH_SHORT).show();
            return;
        }
        File root = ClipboardFileProvider.root(this);
        try {
            if (!root.exists() && !root.mkdirs()) throw new IOException("could not create the clipboard folder");
            File[] old = root.listFiles((dir, name) -> name.startsWith("screenshot-"));
            if (old != null) for (File file : old) file.delete();
            File file = new File(root, "screenshot-" + System.currentTimeMillis() + ".png");
            try (OutputStream stream = new FileOutputStream(file)) {
                if (!bitmap.compress(Bitmap.CompressFormat.PNG, 100, stream)) throw new IOException("PNG encoding failed");
            }
            ArrayList<ClipData.Item> items = new ArrayList<>();
            items.add(new ClipData.Item(ClipboardFileProvider.uriFor(this, file)));
            LinkedHashSet<String> mimes = new LinkedHashSet<>();
            mimes.add(ClipboardAssembly.PNG);
            ClipData clip = buildClip(null, null, items, mimes, false);
            ClipboardManager clipboard = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
            if (clipboard == null) throw new IOException("this device has no clipboard");
            clipboard.setPrimaryClip(clip);
            lastClipDigest = clipDigest(clip);
            // Android 13 and later show their own preview of what was copied.
            if (Build.VERSION.SDK_INT < 33) Toast.makeText(this, "Screenshot copied to the clipboard.", Toast.LENGTH_SHORT).show();
        } catch (Exception ex) {
            Toast.makeText(this, "Could not copy the screenshot: " + ex.getMessage(), Toast.LENGTH_LONG).show();
        } finally {
            bitmap.recycle();
        }
    }

    private void savePNG() {
        if (current == null) {
            Toast.makeText(this, "Wait for the screen to appear before saving.", Toast.LENGTH_SHORT).show();
            return;
        }
        if (Build.VERSION.SDK_INT < 29 && checkSelfPermission(Manifest.permission.WRITE_EXTERNAL_STORAGE) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[]{Manifest.permission.WRITE_EXTERNAL_STORAGE}, REQUEST_WRITE_IMAGES);
            return;
        }
        Bitmap bitmap = current.copy(Bitmap.Config.ARGB_8888, false);
        if (bitmap == null) {
            Toast.makeText(this, "Could not copy the screenshot for saving.", Toast.LENGTH_SHORT).show();
            return;
        }
        String name = "DeskFerry-" + new java.text.SimpleDateFormat("yyyyMMdd-HHmmss", Locale.US).format(new java.util.Date()) + ".png";
        try {
            OutputStream output;
            String location;
            if (Build.VERSION.SDK_INT >= 29) {
                ContentValues values = new ContentValues();
                values.put(MediaStore.Images.Media.DISPLAY_NAME, name);
                values.put(MediaStore.Images.Media.MIME_TYPE, "image/png");
                values.put(MediaStore.Images.Media.RELATIVE_PATH, Environment.DIRECTORY_PICTURES + "/DeskFerry");
                Uri uri = getContentResolver().insert(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, values);
                if (uri == null) throw new IllegalStateException("could not create the image");
                output = getContentResolver().openOutputStream(uri);
                location = "Pictures/DeskFerry/" + name;
            } else {
                File directory = new File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_PICTURES), "DeskFerry");
                if (!directory.exists() && !directory.mkdirs()) throw new IllegalStateException("could not create the Pictures/DeskFerry folder");
                File file = new File(directory, name);
                output = new FileOutputStream(file);
                location = file.getAbsolutePath();
            }
            try (OutputStream stream = output) {
                if (stream == null || !bitmap.compress(Bitmap.CompressFormat.PNG, 100, stream)) throw new IllegalStateException("PNG encoding failed");
            }
            Toast.makeText(this, "Saved " + location, Toast.LENGTH_LONG).show();
        } catch (Exception ex) {
            Toast.makeText(this, ex.getMessage(), Toast.LENGTH_LONG).show();
        } finally {
            bitmap.recycle();
        }
    }

    private void setStatus(String value, Ui.Tone tone, String chip) {
        runOnUiThread(() -> showStatus(value, tone, chip));
    }

    /** Shows the detailed status line and a short design-system status chip. Main thread only. */
    private void showStatus(String value, Ui.Tone tone, String chip) {
        status.setText(value == null ? "Unknown screen error" : value);
        if (statusChip != null) ui.setChip(statusChip, tone, chip);
    }

    private String deviceName() {
        String name = null;
        if (Build.VERSION.SDK_INT >= 25) {
            try {
                name = Settings.Global.getString(getContentResolver(), Settings.Global.DEVICE_NAME);
            } catch (Exception ignored) {
            }
        }
        if (name == null || name.trim().isEmpty()) {
            String model = empty(Build.MODEL);
            String maker = empty(Build.MANUFACTURER);
            name = model.toLowerCase(Locale.ROOT).startsWith(maker.toLowerCase(Locale.ROOT)) ? model : (maker + " " + model).trim();
        }
        name = name.trim();
        return name.isEmpty() ? "Android" : name;
    }

    private static String message(Throwable error) {
        String value = error == null ? "" : empty(error.getMessage());
        return value.isEmpty() ? "unknown screen error" : value;
    }

    /** Zoomable framebuffer view with the remote cursor overlay and remote-control gestures. */
    static final class ZoomImageView extends ImageView {
        interface ZoomListener { void onZoomChanged(float percent, boolean autoFit, boolean userInitiated); }

        interface RemoteInput {
            boolean controlling();
            void onTap(float x, float y);
            void onRightClick(float x, float y);
            void onPointer(float x, float y);
            void onDragStart(float x, float y);
            void onDragMove(float x, float y);
            void onDragEnd(float x, float y);
            void onScroll(float x, float y, float dx, float dy);
            void onScrollEnd();
        }

        private enum Gesture { IDLE, PENDING, PAN, HELD, DRAG, TWO_PENDING, PINCH, SCROLL, DONE }

        private static final long HOLD_MS = 350;
        private static final long TWO_FINGER_TAP_MS = 300;

        private final Matrix transform = new Matrix();
        private final float[] matrixValues = new float[9];
        private final ScaleGestureDetector scaleDetector;
        private final float touchSlop;
        private final Paint cursorPaint = new Paint(Paint.FILTER_BITMAP_FLAG);
        private final Paint markerPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
        private final float[] point = new float[2];
        private ZoomListener zoomListener;
        private RemoteInput remoteInput;
        private float scale = 1f;
        private float requestedScale;
        private float lastX;
        private float lastY;
        private boolean dragging;
        // Remote-control gesture state.
        private Gesture gesture = Gesture.IDLE;
        private float downX;
        private float downY;
        private float twoStartSpan;
        private float twoStartFocusX;
        private float twoStartFocusY;
        private float lastFocusX;
        private float lastFocusY;
        private long twoDownTime;
        private final Runnable holdTask = () -> {
            if (gesture == Gesture.PENDING && remoteInput != null) {
                gesture = Gesture.HELD;
                performHapticFeedback(HapticFeedbackConstants.LONG_PRESS);
                remoteInput.onPointer(downX, downY);
            }
        };
        // Remote cursor.
        private boolean cursorVisible;
        private int cursorX;
        private int cursorY;
        private int cursorHotX;
        private int cursorHotY;
        private Bitmap cursorShape;
        // Touch marker.
        private int markerX;
        private int markerY;
        private long markerUntil;

        ZoomImageView(Context context) {
            super(context);
            setScaleType(ScaleType.MATRIX);
            touchSlop = ViewConfiguration.get(context).getScaledTouchSlop();
            markerPaint.setStyle(Paint.Style.STROKE);
            scaleDetector = new ScaleGestureDetector(context, new ScaleGestureDetector.SimpleOnScaleGestureListener() {
                @Override public boolean onScaleBegin(ScaleGestureDetector detector) {
                    if (getDrawable() == null) return false;
                    if (requestedScale == 0) requestedScale = scale;
                    return true;
                }

                @Override public boolean onScale(ScaleGestureDetector detector) {
                    if (isControlling() && gesture != Gesture.PINCH) return false;
                    float next = clampScale(scale * detector.getScaleFactor());
                    if (Float.isNaN(next) || Float.isInfinite(next) || next == scale) return false;
                    float factor = next / scale;
                    transform.postScale(factor, factor, detector.getFocusX(), detector.getFocusY());
                    scale = next;
                    requestedScale = next;
                    clampTranslation();
                    setImageMatrix(transform);
                    notifyZoom(true);
                    return true;
                }
            });
        }

        void setZoomListener(ZoomListener listener) {
            zoomListener = listener;
        }

        void setRemoteInput(RemoteInput input) {
            remoteInput = input;
        }

        void setAutoFit() {
            requestedScale = 0;
            rebuildTransform();
        }

        /**
         * The shift along one axis that brings start..end inside 0..size with margin on both
         * sides, moving it the least; something larger than the view shows from its start.
         */
        static float panToShow(float start, float end, float size, float margin) {
            if (end - start + 2 * margin > size || start < margin) return margin - start;
            if (end > size - margin) return size - margin - end;
            return 0;
        }

        void setZoomPercent(float percent) {
            requestedScale = clampScale(percent / 100f);
            rebuildTransform();
        }

        /**
         * Pans the least needed so the framebuffer rectangle x, y, w, h shows with margin pixels
         * around it, zooming a fitted, shrunk screen to 100% first so its text can be read.
         */
        void ensureVisible(int x, int y, int w, int h, float margin) {
            Drawable drawable = getDrawable();
            if (drawable == null || getWidth() <= 0 || getHeight() <= 0) return;
            if (requestedScale == 0 && scale < 1f) {
                requestedScale = 1f;
                rebuildTransform();
            }
            android.graphics.RectF box = new android.graphics.RectF(x, y, x + Math.max(1, w), y + Math.max(1, h));
            transform.mapRect(box);
            float dx = panToShow(box.left, box.right, getWidth(), margin);
            float dy = panToShow(box.top, box.bottom, getHeight(), margin);
            if (dx == 0 && dy == 0) return;
            transform.postTranslate(dx, dy);
            clampTranslation();
            setImageMatrix(transform);
            invalidate();
        }

        void setCursor(boolean visible, int x, int y, Bitmap shape, int hotX, int hotY) {
            cursorVisible = visible;
            cursorX = x;
            cursorY = y;
            cursorShape = shape;
            cursorHotX = hotX;
            cursorHotY = hotY;
            invalidate();
        }

        /** Briefly marks where a click lands, in framebuffer pixels. */
        void showTouch(int x, int y) {
            markerX = x;
            markerY = y;
            markerUntil = SystemClock.uptimeMillis() + 350;
            invalidate();
            postDelayed(this::invalidate, 360);
        }

        /** Maps a view point to framebuffer pixels, or null when no framebuffer is shown. */
        int[] toFramebuffer(float x, float y) {
            Drawable drawable = getDrawable();
            if (drawable == null || drawable.getIntrinsicWidth() <= 0 || drawable.getIntrinsicHeight() <= 0) return null;
            transform.getValues(matrixValues);
            return LiveScreenProtocol.viewToFramebuffer(x, y, matrixValues[Matrix.MSCALE_X],
                    matrixValues[Matrix.MTRANS_X], matrixValues[Matrix.MTRANS_Y],
                    drawable.getIntrinsicWidth(), drawable.getIntrinsicHeight());
        }

        @Override
        public void setImageBitmap(Bitmap bitmap) {
            Drawable old = getDrawable();
            int oldWidth = old == null ? 0 : old.getIntrinsicWidth();
            int oldHeight = old == null ? 0 : old.getIntrinsicHeight();
            super.setImageBitmap(bitmap);
            post(() -> {
                Drawable next = getDrawable();
                boolean dimensionsChanged = next == null || oldWidth != next.getIntrinsicWidth() || oldHeight != next.getIntrinsicHeight();
                if (requestedScale == 0 || dimensionsChanged) rebuildTransform();
                else {
                    clampTranslation();
                    setImageMatrix(transform);
                }
            });
        }

        @Override
        protected void onSizeChanged(int width, int height, int oldWidth, int oldHeight) {
            super.onSizeChanged(width, height, oldWidth, oldHeight);
            if (requestedScale == 0) rebuildTransform();
            else {
                clampTranslation();
                setImageMatrix(transform);
            }
        }

        @Override
        protected void onDraw(Canvas canvas) {
            super.onDraw(canvas);
            if (getDrawable() == null) return;
            if (cursorVisible) {
                canvas.save();
                canvas.concat(transform);
                if (cursorShape != null && !cursorShape.isRecycled()) {
                    canvas.drawBitmap(cursorShape, cursorX - cursorHotX, cursorY - cursorHotY, cursorPaint);
                } else {
                    float radius = 4f / Math.max(scale, 0.1f);
                    markerPaint.setStyle(Paint.Style.FILL);
                    markerPaint.setColor(Color.WHITE);
                    canvas.drawCircle(cursorX, cursorY, radius, markerPaint);
                    markerPaint.setStyle(Paint.Style.STROKE);
                    markerPaint.setStrokeWidth(1.5f / Math.max(scale, 0.1f));
                    markerPaint.setColor(Color.BLACK);
                    canvas.drawCircle(cursorX, cursorY, radius, markerPaint);
                }
                canvas.restore();
            }
            long now = SystemClock.uptimeMillis();
            if (now < markerUntil) {
                point[0] = markerX + 0.5f;
                point[1] = markerY + 0.5f;
                transform.mapPoints(point);
                float progress = 1f - (markerUntil - now) / 350f;
                float density = getResources().getDisplayMetrics().density;
                markerPaint.setStyle(Paint.Style.STROKE);
                markerPaint.setStrokeWidth(2f * density);
                markerPaint.setColor(Ui.alpha(Color.rgb(0x4F, 0x8B, 0xFF), 1f - progress));
                canvas.drawCircle(point[0], point[1], (10f + 14f * progress) * density, markerPaint);
                postInvalidateOnAnimation();
            }
        }

        private boolean isControlling() {
            return remoteInput != null && remoteInput.controlling();
        }

        @Override
        public boolean onTouchEvent(MotionEvent event) {
            if (getParent() != null) getParent().requestDisallowInterceptTouchEvent(true);
            scaleDetector.onTouchEvent(event);
            if (isControlling() || gesture != Gesture.IDLE) {
                handleControlTouch(event);
                return true;
            }
            switch (event.getActionMasked()) {
                case MotionEvent.ACTION_DOWN:
                    lastX = event.getX();
                    lastY = event.getY();
                    dragging = true;
                    break;
                case MotionEvent.ACTION_MOVE:
                    if (dragging && event.getPointerCount() == 1 && !scaleDetector.isInProgress()) {
                        pan(event.getX(), event.getY());
                    }
                    break;
                case MotionEvent.ACTION_UP:
                    performClick();
                    dragging = false;
                    break;
                case MotionEvent.ACTION_CANCEL:
                    dragging = false;
                    break;
                case MotionEvent.ACTION_POINTER_UP:
                    if (event.getPointerCount() > 1) {
                        int remaining = event.getActionIndex() == 0 ? 1 : 0;
                        lastX = event.getX(remaining);
                        lastY = event.getY(remaining);
                    }
                    break;
                default:
                    break;
            }
            return true;
        }

        private void pan(float x, float y) {
            transform.postTranslate(x - lastX, y - lastY);
            lastX = x;
            lastY = y;
            clampTranslation();
            setImageMatrix(transform);
        }

        /**
         * Remote-control gestures: tap = click, hold = right click, hold then drag = left drag,
         * two-finger tap = right click, two-finger drag = scroll, pinch = local zoom, and a quick
         * one-finger drag still pans the local view.
         */
        private void handleControlTouch(MotionEvent event) {
            switch (event.getActionMasked()) {
                case MotionEvent.ACTION_DOWN:
                    downX = lastX = event.getX();
                    downY = lastY = event.getY();
                    gesture = isControlling() ? Gesture.PENDING : Gesture.IDLE;
                    removeCallbacks(holdTask);
                    if (gesture == Gesture.PENDING) postDelayed(holdTask, HOLD_MS);
                    break;
                case MotionEvent.ACTION_POINTER_DOWN:
                    removeCallbacks(holdTask);
                    if (gesture == Gesture.PENDING || gesture == Gesture.HELD || gesture == Gesture.PAN) {
                        gesture = Gesture.TWO_PENDING;
                        twoDownTime = event.getEventTime();
                        twoStartSpan = span(event);
                        twoStartFocusX = lastFocusX = focusX(event);
                        twoStartFocusY = lastFocusY = focusY(event);
                    } else if (gesture == Gesture.DRAG) {
                        remoteInput.onDragEnd(lastX, lastY);
                        gesture = Gesture.DONE;
                    }
                    break;
                case MotionEvent.ACTION_MOVE: {
                    float x = event.getX();
                    float y = event.getY();
                    if (event.getPointerCount() == 1) {
                        boolean moved = Math.hypot(x - downX, y - downY) > touchSlop;
                        if (gesture == Gesture.PENDING && moved) {
                            removeCallbacks(holdTask);
                            gesture = Gesture.PAN;
                        } else if (gesture == Gesture.HELD && moved) {
                            gesture = Gesture.DRAG;
                            remoteInput.onDragStart(downX, downY);
                        }
                        if (gesture == Gesture.PAN) pan(x, y);
                        else if (gesture == Gesture.DRAG) remoteInput.onDragMove(x, y);
                        if (gesture != Gesture.PAN) {
                            lastX = x;
                            lastY = y;
                        }
                    } else {
                        float fx = focusX(event);
                        float fy = focusY(event);
                        if (gesture == Gesture.TWO_PENDING) {
                            float spanDelta = Math.abs(span(event) - twoStartSpan);
                            float focusDelta = (float) Math.hypot(fx - twoStartFocusX, fy - twoStartFocusY);
                            if (spanDelta > touchSlop * 2 && spanDelta > focusDelta) {
                                gesture = Gesture.PINCH;
                            } else if (focusDelta > touchSlop) {
                                gesture = Gesture.SCROLL;
                                lastFocusX = fx;
                                lastFocusY = fy;
                            }
                        } else if (gesture == Gesture.SCROLL) {
                            remoteInput.onScroll(fx, fy, fx - lastFocusX, fy - lastFocusY);
                            lastFocusX = fx;
                            lastFocusY = fy;
                        }
                    }
                    break;
                }
                case MotionEvent.ACTION_POINTER_UP:
                    if (gesture == Gesture.TWO_PENDING) {
                        if (event.getEventTime() - twoDownTime <= TWO_FINGER_TAP_MS) {
                            remoteInput.onRightClick(twoStartFocusX, twoStartFocusY);
                        }
                        gesture = Gesture.DONE;
                    } else if (gesture == Gesture.SCROLL || gesture == Gesture.PINCH) {
                        if (gesture == Gesture.SCROLL) remoteInput.onScrollEnd();
                        gesture = Gesture.DONE;
                    }
                    break;
                case MotionEvent.ACTION_UP:
                    removeCallbacks(holdTask);
                    if (gesture == Gesture.PENDING) {
                        remoteInput.onTap(event.getX(), event.getY());
                    } else if (gesture == Gesture.HELD) {
                        remoteInput.onRightClick(downX, downY);
                    } else if (gesture == Gesture.DRAG) {
                        remoteInput.onDragEnd(event.getX(), event.getY());
                    }
                    performClick();
                    gesture = Gesture.IDLE;
                    break;
                case MotionEvent.ACTION_CANCEL:
                    removeCallbacks(holdTask);
                    if (gesture == Gesture.DRAG) remoteInput.onDragEnd(lastX, lastY);
                    if (gesture == Gesture.SCROLL) remoteInput.onScrollEnd();
                    gesture = Gesture.IDLE;
                    break;
                default:
                    break;
            }
        }

        private static float span(MotionEvent event) {
            if (event.getPointerCount() < 2) return 0;
            return (float) Math.hypot(event.getX(0) - event.getX(1), event.getY(0) - event.getY(1));
        }

        private static float focusX(MotionEvent event) {
            float sum = 0;
            for (int i = 0; i < event.getPointerCount(); i++) sum += event.getX(i);
            return sum / Math.max(1, event.getPointerCount());
        }

        private static float focusY(MotionEvent event) {
            float sum = 0;
            for (int i = 0; i < event.getPointerCount(); i++) sum += event.getY(i);
            return sum / Math.max(1, event.getPointerCount());
        }

        @Override public boolean performClick() {
            super.performClick();
            return true;
        }

        private void rebuildTransform() {
            Drawable drawable = getDrawable();
            if (drawable == null || getWidth() <= 0 || getHeight() <= 0 || drawable.getIntrinsicWidth() <= 0 || drawable.getIntrinsicHeight() <= 0) return;
            float fit = Math.min((float) getWidth() / drawable.getIntrinsicWidth(), (float) getHeight() / drawable.getIntrinsicHeight());
            scale = requestedScale == 0 ? fit : requestedScale;
            transform.reset();
            transform.postScale(scale, scale);
            transform.postTranslate((getWidth() - drawable.getIntrinsicWidth() * scale) / 2f,
                    (getHeight() - drawable.getIntrinsicHeight() * scale) / 2f);
            setImageMatrix(transform);
            notifyZoom();
        }

        private void clampTranslation() {
            Drawable drawable = getDrawable();
            if (drawable == null) return;
            transform.getValues(matrixValues);
            float width = drawable.getIntrinsicWidth() * scale;
            float height = drawable.getIntrinsicHeight() * scale;
            float x = matrixValues[Matrix.MTRANS_X];
            float y = matrixValues[Matrix.MTRANS_Y];
            float wantedX = width <= getWidth() ? (getWidth() - width) / 2f : Math.max(getWidth() - width, Math.min(0, x));
            float wantedY = height <= getHeight() ? (getHeight() - height) / 2f : Math.max(getHeight() - height, Math.min(0, y));
            transform.postTranslate(wantedX - x, wantedY - y);
        }

        private void notifyZoom() {
            notifyZoom(false);
        }

        private void notifyZoom(boolean userInitiated) {
            if (zoomListener != null) zoomListener.onZoomChanged(scale * 100f, requestedScale == 0, userInitiated);
        }

        private static float clampScale(float value) {
            return Math.max(.1f, Math.min(16f, value));
        }
    }

    private static String empty(String value) { return value == null ? "" : value.trim(); }
    private int dp(float value) { return (int) (value * getResources().getDisplayMetrics().density + 0.5f); }
}
