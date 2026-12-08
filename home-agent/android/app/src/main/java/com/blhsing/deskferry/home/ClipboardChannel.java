package com.blhsing.deskferry.home;

import java.io.ByteArrayOutputStream;
import java.io.DataInputStream;
import java.io.EOFException;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.atomic.AtomicLong;
import java.util.function.BooleanSupplier;

/**
 * The viewer's end of a screen session's clipboard channel (see "Clipboard sync" in
 * docs/screen-live-protocol.md): a relay connection of its own for the {@code clipboard} service.
 * The client sends a hello line with the session's token and a client hello, reads the server
 * hello line, sends {@code finish}, and then both sides exchange secure records: JSON messages,
 * 0x16 clipboard data and ping/pong. Copies go both ways; files stream from their source while
 * they are sent and to disk while they arrive.
 *
 * <p>Kept free of Android APIs so it can be unit tested on the JVM: the relay stream comes in as
 * an {@link InputStream} and an {@link Output}.
 */
final class ClipboardChannel {
    static final String PROTOCOL = "deskferry-clipboard/1";
    /** Data per 0x16 record, as the Work PC sends it. */
    static final int CHUNK = 256 << 10;
    /** A transfer shows its progress once it has run this long, then every PROGRESS_EVERY_MS. */
    static final long PROGRESS_DELAY_MS = 1000;
    static final long PROGRESS_EVERY_MS = 500;
    private static final int MAX_LINE = 8 << 10;

    /** Writes to the relay stream, waiting while it cannot take more. */
    interface Output {
        void write(byte[] data) throws IOException;
    }

    /** Milliseconds on a monotonic clock; unit tests replace it. */
    interface Clock {
        long now();
    }

    /** What happens on the channel. Called on the reader thread, or the sending thread for progress. */
    interface Listener {
        /** The handshake finished; copies can go both ways. */
        void opened();

        /** A copy from the Work PC arrived in full. */
        void received(ClipboardAssembly.Copy copy);

        /** A copy from the Work PC could not be received (refused for lack of storage, bad data). */
        void receiveFailed(String summary, String error);

        /** A transfer that has run for a second; about twice a second. */
        void progress(boolean outgoing, String summary, long done, long total);

        /** The Work PC put a copy this device sent on its clipboard. */
        void applied(String summary);

        /** The Work PC did not take a copy this device sent. */
        void failed(String summary, String error);
    }

    /** A copy made on this device, to send. */
    static final class Outgoing {
        /** Opens a file's content; read while the copy is sent. */
        interface Opener {
            InputStream open() throws IOException;
        }

        static final class Item {
            final String format;
            final byte[] data;

            Item(String format, byte[] data) {
                this.format = format;
                this.data = data;
            }
        }

        static final class File {
            final String path;
            final boolean dir;
            final long size;
            final Opener opener;

            File(String path, boolean dir, long size, Opener opener) {
                this.path = path;
                this.dir = dir;
                this.size = size;
                this.opener = opener;
            }
        }

        final List<Item> items = new ArrayList<>();
        final List<File> files = new ArrayList<>();
        final List<String> omitted = new ArrayList<>();

        ClipboardAssembly.Header header(long id) {
            List<ClipboardAssembly.Part> parts = new ArrayList<>();
            for (Item item : items) parts.add(ClipboardAssembly.Part.item(item.format, item.data.length));
            List<ClipboardAssembly.Part> fileParts = new ArrayList<>();
            for (File file : files) {
                fileParts.add(file.dir ? ClipboardAssembly.Part.folder(file.path) : ClipboardAssembly.Part.file(file.path, file.size));
            }
            return new ClipboardAssembly.Header(id, parts, fileParts, omitted);
        }

        boolean isEmpty() {
            return items.isEmpty() && files.isEmpty();
        }

        String summary() {
            return header(0).summary();
        }
    }

    /** Reports a transfer's progress once it has run for PROGRESS_DELAY_MS, then every PROGRESS_EVERY_MS. */
    static final class ProgressMeter {
        private final Clock clock;
        private final long started;
        private long last = Long.MIN_VALUE / 2;

        ProgressMeter(Clock clock) {
            this.clock = clock;
            this.started = clock.now();
        }

        /** True when progress should be shown now. */
        boolean due() {
            long now = clock.now();
            if (now - started < PROGRESS_DELAY_MS || now - last < PROGRESS_EVERY_MS) return false;
            last = now;
            return true;
        }

        /** The transfer has been shown at least once, so its end must replace the progress. */
        boolean shown() {
            return last != Long.MIN_VALUE / 2;
        }
    }

    private final byte[] psk;
    private final String token;
    private final InputStream input;
    private final Output output;
    private final ClipboardAssembly receiver;
    private final Listener listener;
    private final Clock clock;
    private final Object writeLock = new Object();
    private final AtomicLong nextId = new AtomicLong();
    private final Map<Long, String> outgoing = new ConcurrentHashMap<>();
    private LiveScreenProtocol.RecordCipher sendCipher;
    private volatile boolean open;
    private volatile boolean closed;
    // Reader thread only.
    private String receiveSummary = "";
    private ProgressMeter receiveMeter;

    ClipboardChannel(byte[] psk, String token, InputStream input, Output output, ClipboardAssembly receiver,
                     Listener listener, Clock clock) {
        this.psk = psk;
        this.token = token;
        this.input = input;
        this.output = output;
        this.receiver = receiver;
        this.listener = listener;
        this.clock = clock;
    }

    /** The hello line the client sends first. */
    static byte[] helloLine(String token, byte[] clientHello) {
        Map<String, Object> hello = MiniJson.newObject();
        hello.put("protocol", PROTOCOL);
        hello.put("token", token);
        hello.put("client_hello", ScreenKeys.base64Url(clientHello));
        return (MiniJson.write(hello) + "\n").getBytes(StandardCharsets.UTF_8);
    }

    /**
     * Runs the channel: the handshake, then records until the stream ends or {@link #close()}.
     * {@code syncOn} false sends {"type":"sync","enable":false} right after the handshake.
     * Returns normally at the end of the stream.
     */
    void run(boolean syncOn) throws IOException {
        LiveScreenProtocol.ClientHandshake handshake = new LiveScreenProtocol.ClientHandshake(psk);
        output.write(helloLine(token, handshake.hello));
        DataInputStream in = new DataInputStream(input);
        Map<String, Object> reply;
        try {
            reply = MiniJson.parseObject(readLine(in));
        } catch (EOFException ex) {
            throw new IOException("the Work PC did not open the clipboard channel", ex);
        }
        String error = MiniJson.string(reply, "error", "");
        if (!error.isEmpty()) throw new IOException(error);
        byte[] serverHello = ScreenKeys.base64UrlDecode(MiniJson.string(reply, "server_hello", ""));
        if (serverHello == null) throw new IOException("the Work PC sent an invalid clipboard channel reply");
        LiveScreenProtocol.SessionKeys keys = handshake.finish(serverHello);
        LiveScreenProtocol.RecordCipher receive = new LiveScreenProtocol.RecordCipher(keys.s2c);
        synchronized (writeLock) {
            sendCipher = new LiveScreenProtocol.RecordCipher(keys.c2s);
        }
        writeRecord(LiveScreenProtocol.REC_FINISH, keys.clientFinish);
        open = true;
        if (!syncOn) setSync(false);
        listener.opened();
        try {
            while (!closed) {
                byte[] plain;
                try {
                    plain = receive.read(in);
                } catch (EOFException ex) {
                    return;
                }
                int length = plain.length - 1;
                switch (plain[0]) {
                    case LiveScreenProtocol.REC_PING:
                        writeRecord(LiveScreenProtocol.REC_PONG, Arrays.copyOfRange(plain, 1, plain.length));
                        break;
                    case LiveScreenProtocol.REC_JSON:
                        onMessage(new String(plain, 1, length, StandardCharsets.UTF_8));
                        break;
                    case LiveScreenProtocol.REC_CLIPBOARD:
                        onData(plain, 1, length);
                        break;
                    default:
                        break;
                }
            }
        } finally {
            open = false;
            receiver.reset();
        }
    }

    /** True once the handshake finished, until the channel ends. */
    boolean isOpen() {
        return open && !closed;
    }

    /** Turns sync on or off for the session, both ways. Any thread; may wait for the stream. */
    void setSync(boolean enable) throws IOException {
        Map<String, Object> message = MiniJson.newObject();
        message.put("type", "sync");
        message.put("enable", enable);
        writeJson(message);
    }

    /** Stops the channel; the reader returns once its stream closes. */
    void close() {
        closed = true;
        open = false;
        receiver.close();
    }

    /**
     * Sends a copy made on this device, streaming its files from their source. Returns true when
     * every byte was sent, false when {@code current} turned false first (a newer copy replaced
     * it). Blocks while the stream cannot take more. A file that cannot be read or changed size is
     * cut or padded with zeros to its announced size, so the stream stays in step.
     */
    boolean send(Outgoing copy, BooleanSupplier current) throws IOException {
        if (!isOpen()) throw new IOException("the clipboard channel is not open");
        long id = nextId.incrementAndGet() & 0xFFFFFFFFL;
        ClipboardAssembly.Header header = copy.header(id);
        String summary = header.summary();
        long total = header.total();
        outgoing.put(id, summary);
        writeJson(headerMessage(header));
        byte[] prefix = {(byte) (id >>> 24), (byte) (id >>> 16), (byte) (id >>> 8), (byte) id};
        ProgressMeter meter = new ProgressMeter(clock);
        long done = 0;
        for (Outgoing.Item item : copy.items) {
            for (int offset = 0; offset < item.data.length; offset += CHUNK) {
                int size = Math.min(CHUNK, item.data.length - offset);
                if (!current.getAsBoolean() || closed) return false;
                writeData(prefix, item.data, offset, size);
                done += size;
                if (meter.due()) listener.progress(true, summary, done, total);
            }
        }
        byte[] buffer = new byte[CHUNK];
        for (Outgoing.File file : copy.files) {
            if (file.dir || file.size <= 0) continue;
            InputStream in = null;
            try {
                try {
                    in = file.opener.open();
                } catch (IOException | RuntimeException ex) {
                    in = null; // padded with zeros below
                }
                long remaining = file.size;
                while (remaining > 0) {
                    int want = (int) Math.min(buffer.length, remaining);
                    int got = in == null ? 0 : readFully(in, buffer, want);
                    if (got < want) {
                        Arrays.fill(buffer, got, want, (byte) 0);
                        if (in != null) {
                            try {
                                in.close();
                            } catch (IOException ignored) {
                                // Padding from here on.
                            }
                            in = null;
                        }
                    }
                    if (!current.getAsBoolean() || closed) return false;
                    writeData(prefix, buffer, 0, want);
                    remaining -= want;
                    done += want;
                    if (meter.due()) listener.progress(true, summary, done, total);
                }
            } finally {
                if (in != null) {
                    try {
                        in.close();
                    } catch (IOException ignored) {
                        // Nothing more to read.
                    }
                }
            }
        }
        return true;
    }

    /** Reads up to {@code want} bytes; fewer only at the end of the stream or on a read error. */
    private static int readFully(InputStream in, byte[] buffer, int want) {
        int got = 0;
        try {
            while (got < want) {
                int n = in.read(buffer, got, want - got);
                if (n < 0) break;
                got += n;
            }
        } catch (IOException | RuntimeException ignored) {
            // The source failed: the rest is padded.
        }
        return got;
    }

    static Map<String, Object> headerMessage(ClipboardAssembly.Header header) {
        Map<String, Object> clipboard = MiniJson.newObject();
        clipboard.put("id", header.id);
        List<Object> items = new ArrayList<>();
        for (ClipboardAssembly.Part item : header.items) {
            Map<String, Object> part = MiniJson.newObject();
            part.put("format", item.format);
            part.put("size", item.size);
            items.add(part);
        }
        if (!items.isEmpty()) clipboard.put("items", items);
        List<Object> files = new ArrayList<>();
        for (ClipboardAssembly.Part file : header.files) {
            Map<String, Object> part = MiniJson.newObject();
            part.put("path", file.path);
            if (file.dir) part.put("dir", true);
            part.put("size", file.dir ? 0L : file.size);
            files.add(part);
        }
        if (!files.isEmpty()) clipboard.put("files", files);
        if (!header.omitted.isEmpty()) clipboard.put("omitted", new ArrayList<Object>(header.omitted));
        Map<String, Object> message = MiniJson.newObject();
        message.put("type", "clipboard");
        message.put("clipboard", clipboard);
        return message;
    }

    /** Parses a "clipboard" message's announcement; ClipboardAssembly validates it. */
    static ClipboardAssembly.Header parseHeader(Map<String, Object> clipboard) {
        List<ClipboardAssembly.Part> items = new ArrayList<>();
        List<Object> itemArray = MiniJson.array(clipboard, "items");
        if (itemArray != null) {
            for (Object value : itemArray) {
                Map<String, Object> item = value instanceof Map ? cast(value) : null;
                items.add(ClipboardAssembly.Part.item(MiniJson.string(item, "format", ""), MiniJson.number(item, "size", -1)));
            }
        }
        List<ClipboardAssembly.Part> files = new ArrayList<>();
        List<Object> fileArray = MiniJson.array(clipboard, "files");
        if (fileArray != null) {
            for (Object value : fileArray) {
                Map<String, Object> file = value instanceof Map ? cast(value) : null;
                String path = MiniJson.string(file, "path", null);
                files.add(MiniJson.bool(file, "dir", false)
                        ? ClipboardAssembly.Part.folder(path)
                        : ClipboardAssembly.Part.file(path, MiniJson.number(file, "size", -1)));
            }
        }
        List<String> omitted = new ArrayList<>();
        List<Object> omittedArray = MiniJson.array(clipboard, "omitted");
        if (omittedArray != null) {
            for (Object value : omittedArray) if (value instanceof String && !((String) value).isEmpty()) omitted.add((String) value);
        }
        return new ClipboardAssembly.Header(MiniJson.number(clipboard, "id", -1), items, files, omitted);
    }

    @SuppressWarnings("unchecked")
    private static Map<String, Object> cast(Object value) {
        return (Map<String, Object>) value;
    }

    private void onMessage(String text) {
        Map<String, Object> message;
        try {
            message = MiniJson.parseObject(text);
        } catch (IOException ignored) {
            return;
        }
        String type = MiniJson.string(message, "type", "");
        switch (type) {
            case "clipboard": {
                Map<String, Object> announced = MiniJson.object(message, "clipboard");
                if (announced == null) return;
                ClipboardAssembly.Header header = parseHeader(announced);
                receiveSummary = header.summary();
                receiveMeter = new ProgressMeter(clock);
                try {
                    ClipboardAssembly.Copy copy = receiver.start(header);
                    if (copy != null) listener.received(copy);
                } catch (IOException ex) {
                    listener.receiveFailed(receiveSummary, message(ex));
                }
                break;
            }
            case "applied":
            case "failed": {
                long id = MiniJson.number(message, "id", -1);
                String summary = outgoing.remove(id);
                String reported = MiniJson.string(message, "summary", "");
                if (!reported.isEmpty()) summary = reported;
                if (summary == null) summary = "the copy";
                if ("applied".equals(type)) {
                    listener.applied(summary);
                } else {
                    listener.failed(summary, MiniJson.string(message, "error", ""));
                }
                break;
            }
            default:
                break;
        }
    }

    private void onData(byte[] record, int offset, int length) {
        try {
            ClipboardAssembly.Copy copy = receiver.add(record, offset, length);
            if (copy != null) {
                listener.received(copy);
            } else if (receiveMeter != null && receiver.total() > 0 && receiveMeter.due()) {
                listener.progress(false, receiveSummary, receiver.received(), receiver.total());
            }
        } catch (IOException ex) {
            listener.receiveFailed(receiveSummary, message(ex));
        }
    }

    private static String message(Throwable error) {
        String text = error.getMessage();
        return text == null || text.isEmpty() ? error.getClass().getSimpleName() : text;
    }

    private void writeJson(Map<String, Object> message) throws IOException {
        writeRecord(LiveScreenProtocol.REC_JSON, MiniJson.write(message).getBytes(StandardCharsets.UTF_8));
    }

    private void writeData(byte[] prefix, byte[] data, int offset, int size) throws IOException {
        byte[] payload = new byte[4 + size];
        System.arraycopy(prefix, 0, payload, 0, 4);
        System.arraycopy(data, offset, payload, 4, size);
        writeRecord(LiveScreenProtocol.REC_CLIPBOARD, payload);
    }

    private void writeRecord(byte type, byte[] payload) throws IOException {
        synchronized (writeLock) {
            if (sendCipher == null) throw new IOException("the clipboard channel is not open");
            if (closed) throw new IOException("the clipboard channel closed");
            output.write(sendCipher.seal(type, payload));
        }
    }

    /** Reads one line of at most MAX_LINE bytes, without its newline. */
    static String readLine(DataInputStream in) throws IOException {
        ByteArrayOutputStream line = new ByteArrayOutputStream();
        while (true) {
            int b = in.read();
            if (b < 0) throw new EOFException("clipboard channel closed during its handshake");
            if (b == '\n') break;
            if (line.size() >= MAX_LINE) throw new IOException("clipboard channel line is too long");
            line.write(b);
        }
        return new String(line.toByteArray(), StandardCharsets.UTF_8).trim();
    }
}
