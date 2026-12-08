package com.blhsing.deskferry.home;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

public class ClipboardAssemblyTest {
    private File root;
    private ClipboardAssembly assembly;

    @Before
    public void setUp() throws IOException {
        root = Files.createTempDirectory("deskferry-clipboard-test").toFile();
        assembly = new ClipboardAssembly(root, dir -> Long.MAX_VALUE / 2, Long.MAX_VALUE);
    }

    @After
    public void tearDown() {
        assembly.close();
        ClipboardAssembly.deleteTree(root);
    }

    static byte[] record(long id, byte[] data, int offset, int length) {
        byte[] out = new byte[5 + length];
        out[0] = LiveScreenProtocol.REC_CLIPBOARD; // the record type the channel passes along at offset 0
        out[1] = (byte) (id >>> 24);
        out[2] = (byte) (id >>> 16);
        out[3] = (byte) (id >>> 8);
        out[4] = (byte) id;
        System.arraycopy(data, offset, out, 5, length);
        return out;
    }

    private ClipboardAssembly.Copy add(long id, byte[] data, int offset, int length) throws IOException {
        byte[] rec = record(id, data, offset, length);
        return assembly.add(rec, 1, rec.length - 1);
    }

    /** Sends {@code data} in records of {@code chunk} bytes; returns what the last one returned. */
    private ClipboardAssembly.Copy send(long id, byte[] data, int chunk) throws IOException {
        ClipboardAssembly.Copy result = null;
        for (int offset = 0; offset < data.length; offset += chunk) {
            assertNull("finished early", result);
            result = add(id, data, offset, Math.min(chunk, data.length - offset));
        }
        return result;
    }

    static byte[] concat(byte[]... parts) {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        for (byte[] part : parts) out.write(part, 0, part.length);
        return out.toByteArray();
    }

    static byte[] utf8(String value) {
        return value.getBytes(StandardCharsets.UTF_8);
    }

    static ClipboardAssembly.Header header(long id, List<ClipboardAssembly.Part> items,
                                           List<ClipboardAssembly.Part> files, String... omitted) {
        return new ClipboardAssembly.Header(id, items, files, Arrays.asList(omitted));
    }

    @Test
    public void assemblesItemsAndFilesSplitAcrossRecords() throws IOException {
        byte[] text = utf8("Hello, 世界");
        byte[] html = utf8("<html><body><b>Hello</b></body></html>");
        byte[] png = new byte[700];
        for (int i = 0; i < png.length; i++) png[i] = (byte) i;
        byte[] biff = new byte[300];
        byte[] report = new byte[1000];
        for (int i = 0; i < report.length; i++) report[i] = (byte) (i * 7);
        byte[] notes = utf8("notes");
        ClipboardAssembly.Header announced = header(7,
                Arrays.asList(ClipboardAssembly.Part.item("text/plain", text.length),
                        ClipboardAssembly.Part.item("text/html", html.length),
                        ClipboardAssembly.Part.item("image/png", png.length),
                        ClipboardAssembly.Part.item("windows:Biff12", biff.length),
                        ClipboardAssembly.Part.item(ClipboardAssembly.SENSITIVE_MARKER, 0)),
                Arrays.asList(ClipboardAssembly.Part.folder("Reports"),
                        ClipboardAssembly.Part.file("Reports/q1.xlsx", report.length),
                        ClipboardAssembly.Part.file("notes.txt", notes.length)),
                "attachments copied from a program such as Outlook (save them as files first)");
        assertEquals("formatted text, an image and 2 files", announced.summary());
        assertEquals(text.length + html.length + png.length + biff.length + report.length + notes.length, announced.total());
        assertNull(assembly.start(announced));
        // Chunks of 97 bytes straddle every part boundary.
        byte[] all = concat(text, html, png, biff, report, notes);
        ClipboardAssembly.Copy copy = null;
        for (int offset = 0; offset < all.length; offset += 97) {
            assertNull(copy);
            copy = add(7, all, offset, Math.min(97, all.length - offset));
            if (copy == null) assertEquals(offset + Math.min(97, all.length - offset), assembly.received());
        }
        assertNotNull(copy);
        assertEquals("Hello, 世界", copy.text);
        assertEquals(new String(html, StandardCharsets.UTF_8), copy.html);
        assertArrayEquals(png, Files.readAllBytes(copy.image.toPath()));
        assertEquals(2, copy.ignoredFormats);
        assertTrue(copy.sensitive);
        assertEquals(3, copy.files.size());
        assertTrue(copy.files.get(0).dir);
        assertTrue(copy.files.get(0).file.isDirectory());
        assertEquals("Reports/q1.xlsx", copy.files.get(1).path);
        assertArrayEquals(report, Files.readAllBytes(copy.files.get(1).file.toPath()));
        assertArrayEquals(notes, Files.readAllBytes(copy.files.get(2).file.toPath()));
        assertEquals(1, copy.omitted.size());
        assertEquals(root, copy.folder.getParentFile());
        assertTrue(copy.files.get(1).file.getCanonicalPath().startsWith(copy.folder.getCanonicalPath()));
        assertEquals(2, copy.topLevelFiles());
    }

    @Test
    public void largeTextHasNoFixedLimit() throws IOException {
        byte[] text = new byte[3 << 20];
        Arrays.fill(text, (byte) 'a');
        assertNull(assembly.start(header(2, Collections.singletonList(ClipboardAssembly.Part.item("text/plain", text.length)),
                Collections.emptyList())));
        ClipboardAssembly.Copy copy = send(2, text, ClipboardChannel.CHUNK);
        assertNotNull(copy);
        assertEquals(text.length, copy.text.length());
        assertTrue(copy.skipped.isEmpty());
    }

    @Test
    public void textBeyondTheMemoryGuardIsReadPastAndReported() throws IOException {
        assembly = new ClipboardAssembly(root, dir -> Long.MAX_VALUE / 2, 10);
        assertNull(assembly.start(header(8,
                Arrays.asList(ClipboardAssembly.Part.item("text/plain", 11), ClipboardAssembly.Part.item("text/html", 2)),
                Collections.emptyList())));
        ClipboardAssembly.Copy copy = send(8, concat(new byte[11], utf8("<p")), 4);
        assertNotNull(copy);
        assertNull(copy.text);
        assertEquals("<p", copy.html);
        assertEquals(1, copy.skipped.size());
        assertTrue(copy.skipped.get(0).startsWith("the text ("));
    }

    @Test
    public void emptyPartsAndFoldersOnlyFinishWithoutRecords() throws IOException {
        ClipboardAssembly.Copy copy = assembly.start(header(3,
                Collections.singletonList(ClipboardAssembly.Part.item("text/plain", 0)),
                Arrays.asList(ClipboardAssembly.Part.folder("Empty"), ClipboardAssembly.Part.folder("Empty/Inner"),
                        ClipboardAssembly.Part.file("Empty/zero.bin", 0))));
        assertNotNull(copy);
        assertEquals("", copy.text);
        assertTrue(copy.files.get(1).file.isDirectory());
        assertTrue(copy.files.get(2).file.isFile());
        assertEquals(0, copy.files.get(2).file.length());
    }

    @Test
    public void emptyPartsBetweenDataAreSkipped() throws IOException {
        byte[] a = utf8("abc");
        byte[] b = utf8("defg");
        assertNull(assembly.start(header(4, Collections.emptyList(),
                Arrays.asList(ClipboardAssembly.Part.file("a.txt", a.length),
                        ClipboardAssembly.Part.file("empty.txt", 0),
                        ClipboardAssembly.Part.file("b.txt", b.length)))));
        assertNull(add(4, new byte[0], 0, 0)); // an empty record
        ClipboardAssembly.Copy copy = send(4, concat(a, b), 2);
        assertNotNull(copy);
        assertArrayEquals(a, Files.readAllBytes(copy.files.get(0).file.toPath()));
        assertEquals(0, copy.files.get(1).file.length());
        assertArrayEquals(b, Files.readAllBytes(copy.files.get(2).file.toPath()));
    }

    @Test
    public void filesStreamToDiskAsTheyArrive() throws IOException {
        byte[] data = new byte[1000];
        assertNull(assembly.start(header(5, Collections.emptyList(),
                Collections.singletonList(ClipboardAssembly.Part.file("big.bin", data.length)))));
        assertNull(add(5, data, 0, 600));
        File[] folders = root.listFiles();
        assertNotNull(folders);
        File partial = new File(new File(folders[0], ClipboardAssembly.FILES_DIR), "big.bin");
        assertEquals(600, partial.length());
        assertNotNull(add(5, data, 600, 400));
        assertEquals(1000, partial.length());
    }

    @Test
    public void newerCopyReplacesPartialOneAndIgnoresItsRecords() throws IOException {
        byte[] old = new byte[100];
        assertNull(assembly.start(header(1, Collections.emptyList(),
                Collections.singletonList(ClipboardAssembly.Part.file("old.bin", old.length)))));
        assertNull(add(1, old, 0, 40));
        File[] partial = root.listFiles();
        assertNotNull(partial);
        assertEquals(1, partial.length);

        byte[] text = utf8("new");
        assertNull(assembly.start(header(2,
                Collections.singletonList(ClipboardAssembly.Part.item("text/plain", text.length)),
                Collections.emptyList())));
        assertFalse("the replaced copy's folder is deleted", partial[0].exists());
        assertNull(add(1, old, 40, 60));
        ClipboardAssembly.Copy copy = add(2, text, 0, text.length);
        assertNotNull(copy);
        assertEquals(2, copy.id);
        assertEquals("new", copy.text);
        assertNull(add(2, text, 0, text.length));
    }

    @Test
    public void finishedCopyDeletesOlderCopyFolders() throws IOException {
        byte[] data = utf8("one");
        assembly.start(header(1, Collections.emptyList(),
                Collections.singletonList(ClipboardAssembly.Part.file("one.txt", data.length))));
        ClipboardAssembly.Copy first = add(1, data, 0, data.length);
        assertNotNull(first);
        assembly.start(header(2, Collections.emptyList(),
                Collections.singletonList(ClipboardAssembly.Part.file("two.txt", data.length))));
        assertTrue("kept until the next copy is complete", first.folder.isDirectory());
        ClipboardAssembly.Copy second = add(2, data, 0, data.length);
        assertNotNull(second);
        assertFalse(first.folder.exists());
        assembly.start(header(3, Collections.singletonList(ClipboardAssembly.Part.item("text/plain", data.length)),
                Collections.emptyList()));
        assertNotNull(add(3, data, 0, data.length));
        assertFalse(second.folder.exists());
    }

    @Test
    public void deleteStaleKeepsNewerFolders() throws IOException {
        File old = new File(root, "100");
        File junk = new File(root, "junk");
        File current = new File(root, "200");
        assertTrue(old.mkdirs() && junk.mkdirs() && current.mkdirs());
        assertTrue(new File(old, "file").createNewFile());
        ClipboardAssembly.deleteStale(root, 150);
        assertFalse(old.exists());
        assertFalse(junk.exists());
        assertTrue(current.exists());
    }

    @Test
    public void refusesCopiesThatDoNotFitOnDisk() throws IOException {
        long free = 100L << 20;
        assembly = new ClipboardAssembly(root, dir -> free, Long.MAX_VALUE);
        try {
            assembly.start(header(5, Collections.singletonList(ClipboardAssembly.Part.item("text/plain", 10)),
                    Collections.singletonList(ClipboardAssembly.Part.file("big.bin", free - ClipboardAssembly.FREE_MARGIN + 1))));
            fail("accepted a copy that leaves less than 64 MiB free");
        } catch (IOException expected) {
            assertTrue(expected.getMessage(), expected.getMessage().startsWith("not enough storage"));
        }
        String[] left = root.list();
        assertTrue(left == null || left.length == 0);
        // Exactly the margin left is fine, and text alone needs no disk space.
        assertNull(assembly.start(header(6, Collections.emptyList(),
                Collections.singletonList(ClipboardAssembly.Part.file("fits.bin", free - ClipboardAssembly.FREE_MARGIN)))));
        assembly.reset();
        assembly = new ClipboardAssembly(root, dir -> 0, Long.MAX_VALUE);
        assertNull(assembly.start(header(7, Collections.singletonList(ClipboardAssembly.Part.item("text/plain", 5)),
                Collections.emptyList())));
    }

    @Test
    public void rejectsUnsafePaths() {
        String[] bad = {"", "/etc/passwd", "../up", "a/../../b", "a/..", "..", ".", "./a", "C:/Windows", "C:x",
                "a\\b", "\\\\server\\share", "a//b", "a/", "dir/name.", "dir/name ", "a<b", "a|b", "a?b", "a*b",
                "a\"b", "a\u0001b"};
        for (String path : bad) {
            try {
                ClipboardAssembly.cleanPath(path);
                fail("accepted " + path);
            } catch (ClipboardAssembly.InvalidCopyException expected) {
                // Rejected.
            }
            try {
                assembly.start(header(9, Collections.emptyList(),
                        Collections.singletonList(ClipboardAssembly.Part.file(path, 1))));
                fail("started a copy with " + path);
            } catch (IOException expected) {
                assertTrue(expected instanceof ClipboardAssembly.InvalidCopyException);
            }
        }
    }

    @Test
    public void acceptsSafePaths() throws IOException {
        for (String path : new String[]{"a", "Reports/q1.xlsx", "資料夾/報告 v2.docx", ".hidden", "a.b/c..d"}) {
            assertEquals(path, ClipboardAssembly.cleanPath(path));
        }
    }

    @Test
    public void makesSafeUniqueFileNames() throws IOException {
        assertEquals("a_b_c.txt", ClipboardAssembly.safeFileName("a:b/c.txt", "file"));
        assertEquals("report", ClipboardAssembly.safeFileName("report. . ", "file"));
        assertEquals("file.png", ClipboardAssembly.safeFileName("...", "file.png"));
        assertEquals("file", ClipboardAssembly.safeFileName(null, "file"));
        Set<String> taken = new HashSet<>();
        assertEquals("a.txt", ClipboardAssembly.uniqueName("a.txt", taken));
        assertEquals("A (2).txt", ClipboardAssembly.uniqueName("A.txt", taken));
        assertEquals("a (3).txt", ClipboardAssembly.uniqueName("a.txt", taken));
        assertEquals("b", ClipboardAssembly.uniqueName("b", taken));
        assertEquals("b (2)", ClipboardAssembly.uniqueName("b", taken));
        for (String name : taken) ClipboardAssembly.cleanPath(name);
    }

    @Test
    public void rejectsInvalidItemsAndIds() {
        List<ClipboardAssembly.Header> bad = new ArrayList<>();
        bad.add(header(1, Collections.singletonList(ClipboardAssembly.Part.item("", 1)), Collections.emptyList()));
        bad.add(header(1, Collections.singletonList(ClipboardAssembly.Part.item("text/plain", -1)), Collections.emptyList()));
        bad.add(header(1, Collections.emptyList(), Collections.singletonList(ClipboardAssembly.Part.file("a", -1))));
        bad.add(header(-1, Collections.emptyList(), Collections.emptyList()));
        bad.add(header(0x1_0000_0000L, Collections.emptyList(), Collections.emptyList()));
        for (ClipboardAssembly.Header value : bad) {
            try {
                assembly.start(value);
                fail("accepted an invalid announcement");
            } catch (IOException expected) {
                assertTrue(expected instanceof ClipboardAssembly.InvalidCopyException);
            }
        }
    }

    @Test
    public void rejectsDataPastTheAnnouncedSizeAndDropsTheCopy() throws IOException {
        assertNull(assembly.start(header(6, Collections.singletonList(ClipboardAssembly.Part.item("text/plain", 3)),
                Collections.singletonList(ClipboardAssembly.Part.file("f", 2)))));
        byte[] data = utf8("abcdefg");
        try {
            add(6, data, 0, data.length);
            fail("accepted extra bytes");
        } catch (ClipboardAssembly.InvalidCopyException expected) {
            assertTrue(expected.getMessage().contains("past"));
        }
        String[] left = root.list();
        assertTrue(left == null || left.length == 0);
        assertNull(add(6, data, 0, 1)); // the dropped copy's records are ignored
    }

    @Test
    public void rejectsShortRecords() {
        try {
            assembly.add(new byte[]{0x16, 0, 0}, 1, 2);
            fail("accepted a record without an id");
        } catch (IOException expected) {
            assertTrue(expected instanceof ClipboardAssembly.InvalidCopyException);
        }
    }

    @Test
    public void largeIdsCompareUnsigned() throws IOException {
        long id = 0xFFFF_FFFEL;
        assertNull(assembly.start(header(id, Collections.singletonList(ClipboardAssembly.Part.item("text/plain", 1)),
                Collections.emptyList())));
        ClipboardAssembly.Copy copy = add(id, utf8("x"), 0, 1);
        assertNotNull(copy);
        assertEquals(id, copy.id);
    }

    @Test
    public void localWriteFailureDropsTheCopy() throws IOException {
        // A file where a folder must go.
        assertNull(assembly.start(header(2, Collections.emptyList(),
                Arrays.asList(ClipboardAssembly.Part.file("a", 1), ClipboardAssembly.Part.file("a/b", 1)))));
        try {
            add(2, utf8("xy"), 0, 2);
            fail("wrote a file below a file");
        } catch (IOException expected) {
            assertFalse(expected instanceof ClipboardAssembly.InvalidCopyException);
        }
        String[] left = root.list();
        assertTrue(left == null || left.length == 0);
    }

    @Test
    public void closeDropsThePartialCopyAndIgnoresLaterRecords() throws IOException {
        assertNull(assembly.start(header(1, Collections.emptyList(),
                Collections.singletonList(ClipboardAssembly.Part.file("a.bin", 10)))));
        assertNull(add(1, new byte[4], 0, 4));
        assembly.close();
        String[] left = root.list();
        assertTrue(left == null || left.length == 0);
        assertNull(add(1, new byte[6], 0, 6));
    }

    @Test
    public void mimeTypes() {
        assertEquals("image/png", ClipboardAssembly.mimeForName("shot.PNG"));
        assertEquals("text/plain", ClipboardAssembly.mimeForName("notes.txt"));
        assertEquals("application/pdf", ClipboardAssembly.mimeForName("a.b.pdf"));
        assertEquals("application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
                ClipboardAssembly.mimeForName("q1.xlsx"));
        assertEquals("application/octet-stream", ClipboardAssembly.mimeForName("README"));
        assertEquals("application/octet-stream", ClipboardAssembly.mimeForName("trailing."));
        assertEquals("application/octet-stream", ClipboardAssembly.mimeForName(null));
    }

    private static ClipboardAssembly.Copy copyWith(String text, String html, boolean image, String... paths) {
        ClipboardAssembly.Copy copy = new ClipboardAssembly.Copy(1);
        copy.text = text;
        copy.html = html;
        if (image) copy.image = new File("clipboard.png");
        for (String path : paths) {
            boolean dir = path.endsWith("/");
            String clean = dir ? path.substring(0, path.length() - 1) : path;
            copy.files.add(new ClipboardAssembly.Entry(clean, dir, new File(clean)));
        }
        return copy;
    }

    @Test
    public void summaries() {
        assertEquals("text", ClipboardAssembly.summary(copyWith("a", null, false)));
        assertEquals("formatted text", ClipboardAssembly.summary(copyWith("a", "<b>a</b>", false)));
        assertEquals("an image", ClipboardAssembly.summary(copyWith(null, null, true)));
        assertEquals("1 file", ClipboardAssembly.summary(copyWith(null, null, false, "a.txt")));
        assertEquals("formatted text and 2 files", ClipboardAssembly.summary(
                copyWith("a", "<b>a</b>", false, "Reports/", "Reports/q1.xlsx", "notes.txt")));
        assertEquals("text, an image and 1 file", ClipboardAssembly.summary(copyWith("a", null, true, "a.txt")));
        assertEquals("nothing", ClipboardAssembly.summary(copyWith(null, null, false)));
        assertEquals("formatted text", header(1, Collections.singletonList(ClipboardAssembly.Part.item("text/rtf", 1)),
                Collections.emptyList()).summary());
        assertEquals("app data", header(1, Collections.singletonList(ClipboardAssembly.Part.item("windows:Biff12", 1)),
                Collections.emptyList()).summary());
    }

    @Test
    public void statusTexts() {
        ClipboardAssembly.Copy copy = copyWith("a", "<b>a</b>", false, "a.txt", "b.txt");
        assertEquals("Copied formatted text and 2 files from the Work PC.", ClipboardAssembly.statusText(copy));
        copy.omitted.add("windows:Embed Source (12 MB)");
        copy.skipped.add("the formatting (too large for the Android clipboard)");
        assertEquals("Copied formatted text and 2 files from the Work PC; left out windows:Embed Source (12 MB), "
                + "the formatting (too large for the Android clipboard).", ClipboardAssembly.statusText(copy));

        ClipboardAssembly.Copy appData = copyWith(null, null, false);
        appData.ignoredFormats = 2;
        assertEquals("The Work PC copied app data that Android cannot paste.", ClipboardAssembly.statusText(appData));

        ClipboardAssembly.Copy failed = copyWith("a", null, false);
        failed.failure = "Android refused it";
        assertEquals("Could not copy text from the Work PC: Android refused it", ClipboardAssembly.statusText(failed));
    }

    @Test
    public void progressTexts() {
        assertEquals("Copying 2 files from the Work PC: 340 MB of 1.2 GB (27%)",
                ClipboardAssembly.progressText(false, "2 files", 340L << 20, (long) (1.2 * (1L << 30))));
        assertEquals("Sending an image to the Work PC: 512 KB of 2.0 MB (25%)",
                ClipboardAssembly.progressText(true, "an image", 512 << 10, 2 << 20));
        assertEquals("Sending text to the Work PC: 0 KB of 0 KB (100%)", ClipboardAssembly.progressText(true, "text", 0, 0));
    }

    @Test
    public void joinsAndSizes() {
        assertEquals("", ClipboardAssembly.joinList(Collections.emptyList()));
        assertEquals("a and b", ClipboardAssembly.joinList(Arrays.asList("a", "b")));
        assertEquals("a, b and c", ClipboardAssembly.joinList(Arrays.asList("a", "b", "c")));
        assertEquals("1 KB", ClipboardAssembly.sizeText(12));
        assertEquals("2 KB", ClipboardAssembly.sizeText(2048));
        assertEquals("1.5 MB", ClipboardAssembly.sizeText(3L << 19));
        assertEquals("64 MB", ClipboardAssembly.sizeText(64L << 20));
        assertEquals("2.0 GB", ClipboardAssembly.sizeText(2L << 30));
    }
}
