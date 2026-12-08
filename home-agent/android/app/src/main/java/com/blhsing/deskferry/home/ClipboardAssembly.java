package com.blhsing.deskferry.home;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Locale;
import java.util.concurrent.atomic.AtomicLong;

/**
 * Receives the copies the Work PC sends on the clipboard channel (see "Clipboard sync" in
 * docs/screen-live-protocol.md): a "clipboard" message announces a copy, then its parts' bytes
 * follow, concatenated, in 0x16 records that start with the copy's 4-byte id.
 *
 * <p>Files and the PNG image are written to disk as their bytes arrive, into a folder per copy
 * ({@code root/<n>/}); text and HTML are kept in memory. Formats Android cannot paste
 * ({@code windows:*}, RTF) are read past and dropped. A copy whose files do not fit on the disk
 * (keeping {@link #FREE_MARGIN} free) is refused. There is no size limit otherwise. Used from the
 * channel's reader thread; synchronized so another thread can close it. Kept free of Android APIs
 * so it can be unit tested on the JVM.
 */
final class ClipboardAssembly {
    /** Kept free on the disk that receives a copy's files. */
    static final long FREE_MARGIN = 64L << 20;
    static final String TEXT = "text/plain";
    static final String HTML = "text/html";
    static final String RTF = "text/rtf";
    static final String PNG = "image/png";
    /** Markers password managers set; they travel as ordinary windows: formats. */
    static final String SENSITIVE_MARKER = "windows:ExcludeClipboardContentFromMonitorProcessing";
    static final String HISTORY_MARKER = "windows:CanIncludeInClipboardHistory";
    /** Folder of a copy's files, under its copy folder. */
    static final String FILES_DIR = "files";
    /** Folder of a copy's image item, under its copy folder. */
    static final String ITEMS_DIR = "items";
    static final String IMAGE_NAME = "clipboard.png";

    /** Copy folder numbers, unique within the process and increasing across launches. */
    private static final AtomicLong NEXT_FOLDER = new AtomicLong(System.currentTimeMillis());

    /** The copy breaks the protocol (a bad path or size); it is dropped. */
    static final class InvalidCopyException extends IOException {
        InvalidCopyException(String message) {
            super(message);
        }
    }

    /** Free space on the disk holding a folder; unit tests replace it. */
    interface FreeSpace {
        long usable(File dir);
    }

    /** An item ({@code format}) or file ({@code path}) of an announced copy. */
    static final class Part {
        final String format;
        final String path;
        final boolean dir;
        final long size;

        Part(String format, String path, boolean dir, long size) {
            this.format = format;
            this.path = path;
            this.dir = dir;
            this.size = size;
        }

        static Part item(String format, long size) {
            return new Part(format, null, false, size);
        }

        static Part file(String path, long size) {
            return new Part(null, path, false, size);
        }

        static Part folder(String path) {
            return new Part(null, path, true, 0);
        }
    }

    /** A "clipboard" message's announcement. */
    static final class Header {
        final long id;
        final List<Part> items;
        final List<Part> files;
        final List<String> omitted;

        Header(long id, List<Part> items, List<Part> files, List<String> omitted) {
            this.id = id;
            this.items = items == null ? Collections.emptyList() : items;
            this.files = files == null ? Collections.emptyList() : files;
            this.omitted = omitted == null ? Collections.emptyList() : omitted;
        }

        /** Every byte the copy carries. */
        long total() {
            long total = 0;
            for (Part item : items) total += Math.max(0, item.size);
            for (Part file : files) if (!file.dir) total += Math.max(0, file.size);
            return total;
        }

        /** What the copy holds, like the Work PC's summary: "formatted text and 2 files". */
        String summary() {
            boolean html = false, text = false, image = false;
            for (Part item : items) {
                html |= HTML.equals(item.format) || RTF.equals(item.format);
                text |= TEXT.equals(item.format);
                image |= PNG.equals(item.format);
            }
            int top = 0;
            for (Part file : files) if (file.path != null && file.path.indexOf('/') < 0) top++;
            return summarize(html, text, image, top, !items.isEmpty());
        }
    }

    /** A file or folder of a finished copy. */
    static final class Entry {
        final String path;
        final boolean dir;
        final File file;

        Entry(String path, boolean dir, File file) {
            this.path = path;
            this.dir = dir;
            this.file = file;
        }
    }

    /** A finished copy, ready for the Android clipboard. */
    static final class Copy {
        final long id;
        /** The copy's folder, or null when it has no image or files. */
        File folder;
        String text;
        String html;
        File image;
        final List<Entry> files = new ArrayList<>();
        /** What the Work PC left out, as it listed it. */
        final List<String> omitted = new ArrayList<>();
        /** What this device left out. */
        final List<String> skipped = new ArrayList<>();
        /** Formats announced that Android cannot paste, such as windows:Biff12. */
        int ignoredFormats;
        /** A password manager marked the copy private. */
        boolean sensitive;
        /** Set when the copy could not be put on the clipboard. */
        String failure;

        Copy(long id) {
            this.id = id;
        }

        /** Top-level files and folders, as the Work PC's summary counts them. */
        int topLevelFiles() {
            int count = 0;
            for (Entry entry : files) if (entry.path.indexOf('/') < 0) count++;
            return count;
        }
    }

    /** Where a data part's bytes go. */
    private static final class Sink {
        final long size;
        long written;
        /** In-memory text, or null. */
        ByteArrayOutputStream text;
        /** On-disk target, or null to drop the bytes. */
        File target;
        OutputStream out;
        String format;

        Sink(long size) {
            this.size = size;
        }
    }

    private final File root;
    private final FreeSpace freeSpace;
    private final long memoryLimit;
    private Header header;
    private Copy copy;
    private File folder;
    private final List<Sink> sinks = new ArrayList<>();
    private int index;
    private long received;
    private long total;
    private boolean closed;

    /** {@code root} holds the copy folders, normally {@code cacheDir/clipboard}. */
    ClipboardAssembly(File root) {
        this(root, File::getUsableSpace, Runtime.getRuntime().maxMemory() / 4);
    }

    /**
     * @param memoryLimit a text item larger than this is dropped (and reported) instead of
     *                    exhausting the app's memory
     */
    ClipboardAssembly(File root, FreeSpace freeSpace, long memoryLimit) {
        this.root = root;
        this.freeSpace = freeSpace;
        this.memoryLimit = memoryLimit;
    }

    /** The folder number the next copy will use; folders below it at startup are stale. */
    static long nextFolderNumber() {
        return NEXT_FOLDER.get();
    }

    /**
     * Deletes the copy folders under {@code root} numbered below {@code before}, and anything
     * else that is not a copy folder. Any thread.
     */
    static void deleteStale(File root, long before) {
        File[] entries = root.listFiles();
        if (entries == null) return;
        for (File entry : entries) {
            long number = folderNumber(entry.getName());
            if (number < 0 || number < before) deleteTree(entry);
        }
    }

    /** Bytes received of the copy in progress. */
    synchronized long received() {
        return received;
    }

    /** Bytes the copy in progress carries. */
    synchronized long total() {
        return total;
    }

    /**
     * Starts the copy {@code next} announces, dropping any copy still being received. Returns
     * the copy when it is already complete (no data at all), or null while its records are due.
     *
     * @throws IOException when the announcement is invalid or the files do not fit on the disk;
     *                     the copy is dropped
     */
    synchronized Copy start(Header next) throws IOException {
        abandon();
        if (closed) return null;
        validate(next);
        Copy started = new Copy(next.id);
        started.omitted.addAll(next.omitted);
        long diskBytes = 0;
        boolean pngSeen = false, textSeen = false, htmlSeen = false;
        for (Part item : next.items) {
            if (PNG.equals(item.format) && !pngSeen) diskBytes += item.size;
            pngSeen |= PNG.equals(item.format);
            started.sensitive |= SENSITIVE_MARKER.equals(item.format);
        }
        for (Part file : next.files) if (!file.dir) diskBytes += file.size;
        header = next;
        copy = started;
        total = next.total();
        received = 0;
        index = 0;
        try {
            if (diskBytes > 0 || !next.files.isEmpty()) {
                File dir = folder();
                long free = freeSpace.usable(dir);
                if (free - FREE_MARGIN < diskBytes) {
                    throw new IOException("not enough storage for the copied files: they need " + sizeText(diskBytes)
                            + " and " + sizeText(Math.max(0, free)) + " is free");
                }
            }
            pngSeen = false;
            for (Part item : next.items) {
                Sink sink = new Sink(item.size);
                boolean isText = TEXT.equals(item.format), isHtml = HTML.equals(item.format);
                if ((isText && !textSeen) || (isHtml && !htmlSeen)) {
                    if (isText) textSeen = true; else htmlSeen = true;
                    if (item.size <= memoryLimit && item.size <= Integer.MAX_VALUE - 8) {
                        sink.text = new ByteArrayOutputStream((int) Math.min(item.size, 1 << 20));
                        sink.format = item.format;
                    } else {
                        started.skipped.add((isHtml ? "the formatting" : "the text")
                                + " (" + sizeText(item.size) + ", too large for this device's memory)");
                    }
                } else if (PNG.equals(item.format) && !pngSeen) {
                    pngSeen = true;
                    sink.target = new File(new File(folder(), ITEMS_DIR), IMAGE_NAME);
                    started.image = sink.target;
                } else if (!isText && !isHtml && !PNG.equals(item.format)) {
                    started.ignoredFormats++; // windows:*, text/rtf: Android cannot paste them
                }
                sinks.add(sink);
            }
            for (Part file : next.files) {
                String clean = cleanPath(file.path);
                File target = new File(new File(folder(), FILES_DIR), clean.replace('/', File.separatorChar));
                started.files.add(new Entry(clean, file.dir, target));
                if (file.dir) {
                    if (!target.isDirectory() && !target.mkdirs()) throw new IOException("cannot create folder " + clean);
                    continue;
                }
                Sink sink = new Sink(file.size);
                sink.target = target;
                sinks.add(sink);
            }
            return advance();
        } catch (IOException ex) {
            abandon();
            throw ex;
        }
    }

    /**
     * Takes a 0x16 record's payload (id, then data). Returns the copy once its last byte arrived,
     * otherwise null; records of another id (a replaced copy) are ignored.
     *
     * @throws IOException when the record is malformed, exceeds the announced sizes or cannot
     *                     be written; the copy is dropped
     */
    synchronized Copy add(byte[] record, int offset, int length) throws IOException {
        if (length < 4) throw new InvalidCopyException("short clipboard record");
        if (closed) return null;
        long id = recordId(record, offset);
        if (header == null || id != header.id) return null;
        int position = offset + 4;
        int end = offset + length;
        try {
            if (end - position > total - received) {
                throw new InvalidCopyException("clipboard record past the announced size");
            }
            while (position < end) {
                Copy done = advance();
                if (done != null || index >= sinks.size()) {
                    throw new InvalidCopyException("clipboard record past the announced size");
                }
                Sink sink = sinks.get(index);
                int take = (int) Math.min(sink.size - sink.written, end - position);
                write(sink, record, position, take);
                position += take;
                received += take;
            }
            return advance();
        } catch (IOException ex) {
            abandon();
            throw ex;
        }
    }

    /** The id of the copy a 0x16 record belongs to. */
    static long recordId(byte[] record, int offset) {
        return ((record[offset] & 0xFFL) << 24) | ((record[offset + 1] & 0xFFL) << 16)
                | ((record[offset + 2] & 0xFFL) << 8) | (record[offset + 3] & 0xFFL);
    }

    /** Drops a copy still being received, with its folder. */
    synchronized void reset() {
        abandon();
    }

    /** Drops any copy still being received and stops taking records. Any thread. */
    synchronized void close() {
        closed = true;
        abandon();
    }

    /** Moves past finished parts; returns the copy when every part is complete. */
    private Copy advance() throws IOException {
        while (index < sinks.size()) {
            Sink sink = sinks.get(index);
            if (sink.written < sink.size) return null;
            finishSink(sink);
            index++;
        }
        Copy done = copy;
        File doneFolder = folder;
        done.folder = doneFolder;
        header = null;
        copy = null;
        folder = null;
        sinks.clear();
        index = 0;
        // The clipboard now moves to this copy; older copies' files are no longer needed.
        deleteStale(root, doneFolder != null ? folderNumber(doneFolder.getName()) : NEXT_FOLDER.get());
        return done;
    }

    private void write(Sink sink, byte[] data, int offset, int length) throws IOException {
        sink.written += length;
        if (sink.text != null) {
            sink.text.write(data, offset, length);
        } else if (sink.target != null) {
            if (sink.out == null) sink.out = open(sink.target);
            sink.out.write(data, offset, length);
        }
    }

    private void finishSink(Sink sink) throws IOException {
        if (sink.text != null) {
            String value = new String(sink.text.toByteArray(), StandardCharsets.UTF_8);
            if (TEXT.equals(sink.format)) copy.text = value; else copy.html = value;
            sink.text = null;
        } else if (sink.target != null) {
            if (sink.out == null) sink.out = open(sink.target); // an empty part
            sink.out.close();
            sink.out = null;
        }
    }

    private static OutputStream open(File target) throws IOException {
        File parent = target.getParentFile();
        if (parent != null && !parent.isDirectory() && !parent.mkdirs()) {
            throw new IOException("cannot create folder for " + target.getName());
        }
        return new FileOutputStream(target);
    }

    private File folder() throws IOException {
        if (folder == null) {
            File next = new File(root, Long.toString(NEXT_FOLDER.getAndIncrement()));
            if (!next.mkdirs()) throw new IOException("cannot create the clipboard folder");
            folder = next;
        }
        return folder;
    }

    /** Drops the copy being received and its folder. */
    private void abandon() {
        for (Sink sink : sinks) {
            if (sink.out != null) {
                try {
                    sink.out.close();
                } catch (IOException ignored) {
                    // Deleted below.
                }
            }
        }
        sinks.clear();
        if (folder != null) deleteTree(folder);
        folder = null;
        header = null;
        copy = null;
        index = 0;
        received = 0;
        total = 0;
    }

    private static void validate(Header next) throws InvalidCopyException {
        if (next.id < 0 || next.id > 0xFFFFFFFFL) throw new InvalidCopyException("invalid clipboard id");
        for (Part item : next.items) {
            if (item.format == null || item.format.isEmpty() || item.size < 0) {
                throw new InvalidCopyException("invalid clipboard item");
            }
        }
        for (Part file : next.files) {
            cleanPath(file.path);
            if (!file.dir && file.size < 0) throw new InvalidCopyException("invalid clipboard file");
        }
    }

    /**
     * Checks a file path from the other PC: relative, separated by {@code /}, without {@code ..},
     * {@code .}, empty segments, a drive, a leading {@code /}, a backslash or characters Windows
     * forbids in names, nor trailing dots or spaces. Returns it unchanged when safe.
     */
    static String cleanPath(String path) throws InvalidCopyException {
        if (path == null || path.isEmpty() || path.startsWith("/") || path.indexOf('\\') >= 0
                || path.indexOf(':') >= 0) {
            throw new InvalidCopyException("unsafe clipboard file path " + quote(path));
        }
        for (String segment : path.split("/", -1)) {
            if (!safeName(segment)) throw new InvalidCopyException("unsafe clipboard file path " + quote(path));
        }
        return path;
    }

    private static boolean safeName(String segment) {
        if (segment.isEmpty() || segment.equals(".") || segment.equals("..")) return false;
        for (int i = 0; i < segment.length(); i++) {
            char c = segment.charAt(i);
            if (c < 0x20 || "<>\"|?*:/\\".indexOf(c) >= 0) return false;
        }
        char last = segment.charAt(segment.length() - 1);
        return last != '.' && last != ' ';
    }

    /**
     * Turns a display name from another app into a file name the path rules accept: forbidden
     * characters become "_", trailing dots and spaces go, and an empty result becomes
     * {@code fallback}.
     */
    static String safeFileName(String name, String fallback) {
        StringBuilder out = new StringBuilder();
        if (name != null) {
            for (int i = 0; i < name.length(); i++) {
                char c = name.charAt(i);
                out.append(c < 0x20 || "<>\"|?*:/\\".indexOf(c) >= 0 ? '_' : c);
            }
        }
        int end = out.length();
        while (end > 0 && (out.charAt(end - 1) == '.' || out.charAt(end - 1) == ' ')) end--;
        String value = out.substring(0, end).trim();
        if (value.isEmpty() || !safeName(value)) value = fallback;
        return value;
    }

    /** {@code name}, or "name (2).ext" and so on when an earlier file took it (case-insensitive). */
    static String uniqueName(String name, java.util.Set<String> taken) {
        String candidate = name;
        int dot = name.lastIndexOf('.');
        String base = dot > 0 ? name.substring(0, dot) : name;
        String ext = dot > 0 ? name.substring(dot) : "";
        for (int n = 2; taken.contains(candidate.toLowerCase(Locale.ROOT)); n++) {
            candidate = base + " (" + n + ")" + ext;
        }
        taken.add(candidate.toLowerCase(Locale.ROOT));
        return candidate;
    }

    /** The MIME type Android apps expect for a file name; application/octet-stream when unknown. */
    static String mimeForName(String name) {
        int dot = name == null ? -1 : name.lastIndexOf('.');
        if (dot < 0 || dot == name.length() - 1) return "application/octet-stream";
        switch (name.substring(dot + 1).toLowerCase(Locale.ROOT)) {
            case "txt": case "log": case "ini": case "cfg": return "text/plain";
            case "md": return "text/markdown";
            case "csv": return "text/csv";
            case "tsv": return "text/tab-separated-values";
            case "htm": case "html": return "text/html";
            case "xml": return "text/xml";
            case "json": return "application/json";
            case "rtf": return "application/rtf";
            case "pdf": return "application/pdf";
            case "png": return "image/png";
            case "jpg": case "jpeg": return "image/jpeg";
            case "gif": return "image/gif";
            case "bmp": return "image/bmp";
            case "webp": return "image/webp";
            case "heic": return "image/heic";
            case "svg": return "image/svg+xml";
            case "tif": case "tiff": return "image/tiff";
            case "mp3": return "audio/mpeg";
            case "wav": return "audio/wav";
            case "m4a": return "audio/mp4";
            case "mp4": return "video/mp4";
            case "mov": return "video/quicktime";
            case "zip": return "application/zip";
            case "7z": return "application/x-7z-compressed";
            case "rar": return "application/vnd.rar";
            case "gz": return "application/gzip";
            case "doc": return "application/msword";
            case "docx": return "application/vnd.openxmlformats-officedocument.wordprocessingml.document";
            case "xls": return "application/vnd.ms-excel";
            case "xlsx": return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet";
            case "ppt": return "application/vnd.ms-powerpoint";
            case "pptx": return "application/vnd.openxmlformats-officedocument.presentationml.presentation";
            default: return "application/octet-stream";
        }
    }

    /** The Work PC's summary wording: "formatted text, an image and 2 files", "app data", "nothing". */
    static String summarize(boolean formatted, boolean text, boolean image, int topLevelFiles, boolean anyItems) {
        List<String> parts = new ArrayList<>();
        if (formatted) parts.add("formatted text");
        else if (text) parts.add("text");
        if (image) parts.add("an image");
        if (topLevelFiles == 1) parts.add("1 file");
        else if (topLevelFiles > 1) parts.add(topLevelFiles + " files");
        if (parts.isEmpty() && anyItems) parts.add("app data");
        return parts.isEmpty() ? "nothing" : joinList(parts);
    }

    /** What a received copy put on the Android clipboard. */
    static String summary(Copy copy) {
        return summarize(copy.html != null, copy.text != null, copy.image != null, copy.topLevelFiles(),
                copy.ignoredFormats > 0);
    }

    /** The status line after a received copy: "Copied formatted text and 2 files from the Work PC.", then what was left out. */
    static String statusText(Copy copy) {
        if (copy.failure != null) return "Could not copy " + summary(copy) + " from the Work PC: " + copy.failure;
        StringBuilder text = new StringBuilder();
        if (copy.html == null && copy.text == null && copy.image == null && copy.files.isEmpty()) {
            text.append(copy.ignoredFormats > 0
                    ? "The Work PC copied app data that Android cannot paste"
                    : "The Work PC copied nothing Android can paste");
        } else {
            text.append("Copied ").append(summary(copy)).append(" from the Work PC");
        }
        List<String> left = new ArrayList<>(copy.omitted);
        left.addAll(copy.skipped);
        if (!left.isEmpty()) text.append("; left out ").append(String.join(", ", left));
        return text.append('.').toString();
    }

    /** "Copying 2 files from the Work PC: 340 MB of 1.2 GB (28%)" or "Sending … to the Work PC: …". */
    static String progressText(boolean outgoing, String summary, long done, long total) {
        long percent = total > 0 ? Math.min(100, done * 100 / total) : 100;
        return (outgoing ? "Sending " + summary + " to the Work PC: " : "Copying " + summary + " from the Work PC: ")
                + sizeText(done) + " of " + sizeText(total) + " (" + percent + "%)";
    }

    /** "a", "a and b", "a, b and c". */
    static String joinList(List<String> parts) {
        if (parts.isEmpty()) return "";
        if (parts.size() == 1) return parts.get(0);
        return String.join(", ", parts.subList(0, parts.size() - 1)) + " and " + parts.get(parts.size() - 1);
    }

    /** Sizes as the Work PC writes them: "12 KB", "3.4 MB", "340 MB", "1.2 GB". */
    static String sizeText(long bytes) {
        if (bytes >= 1L << 30) return String.format(Locale.US, "%.1f GB", bytes / (double) (1L << 30));
        if (bytes >= 10L << 20) return (bytes >> 20) + " MB";
        if (bytes >= 1L << 20) return String.format(Locale.US, "%.1f MB", bytes / (double) (1L << 20));
        return (bytes + 1023) / 1024 + " KB";
    }

    private static long folderNumber(String name) {
        if (name.isEmpty() || name.length() > 18) return -1;
        for (int i = 0; i < name.length(); i++) if (name.charAt(i) < '0' || name.charAt(i) > '9') return -1;
        return Long.parseLong(name);
    }

    static void deleteTree(File file) {
        File[] children = file.listFiles();
        if (children != null) for (File child : children) deleteTree(child);
        //noinspection ResultOfMethodCallIgnored
        file.delete();
    }

    private static String quote(String value) {
        return value == null ? "(none)" : "\"" + value + "\"";
    }
}
