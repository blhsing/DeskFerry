package com.blhsing.deskferry.home;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import java.io.ByteArrayInputStream;
import java.io.DataInputStream;
import java.io.File;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.security.KeyPair;
import java.security.interfaces.ECPublicKey;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.concurrent.LinkedBlockingQueue;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.atomic.AtomicReference;
import javax.crypto.KeyAgreement;
import okio.ByteString;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

/** The clipboard channel against a fake Work side that follows docs/screen-live-protocol.md. */
public class ClipboardChannelTest {
    private static final String TOKEN = "0123456789abcdef0123456789abcdef";
    private final byte[] psk = ScreenKeys.decodeScreenKey(ScreenKeys.deriveScreenKey("room", "secret"));
    private File root;
    private File workRoot;
    /** Bytes from the Work side to the client, and from the client to the Work side. */
    private ScreenViewerActivity.StreamPipe toClient;
    private ScreenViewerActivity.StreamPipe toWork;
    private Events events;
    private ClipboardChannel channel;
    private Thread clientThread;
    private final AtomicReference<Throwable> clientError = new AtomicReference<>();

    /** Records listener calls. */
    static final class Events implements ClipboardChannel.Listener {
        final LinkedBlockingQueue<Object[]> queue = new LinkedBlockingQueue<>();

        @Override public void opened() { queue.add(new Object[]{"opened"}); }
        @Override public void received(ClipboardAssembly.Copy copy) { queue.add(new Object[]{"received", copy}); }
        @Override public void receiveFailed(String summary, String error) { queue.add(new Object[]{"receiveFailed", summary, error}); }
        @Override public void progress(boolean outgoing, String summary, long done, long total) {
            queue.add(new Object[]{"progress", outgoing, summary, done, total});
        }
        @Override public void applied(String summary) { queue.add(new Object[]{"applied", summary}); }
        @Override public void failed(String summary, String error) { queue.add(new Object[]{"failed", summary, error}); }

        Object[] next(String kind) throws InterruptedException {
            while (true) {
                Object[] event = queue.poll(10, TimeUnit.SECONDS);
                assertNotNull("no " + kind + " event", event);
                if (event[0].equals(kind)) return event;
                if (!"progress".equals(event[0])) fail("expected " + kind + ", got " + event[0] + " " + Arrays.toString(event));
            }
        }
    }

    /** The Work end of the channel: handshake and secure records. */
    final class FakeWork {
        final DataInputStream in = new DataInputStream(toWork);
        LiveScreenProtocol.RecordCipher send;
        LiveScreenProtocol.RecordCipher receive;
        Map<String, Object> hello;

        /** Reads the client hello and answers it; returns the client's finish as checked. */
        void handshake(byte[] workPsk) throws Exception {
            hello = MiniJson.parseObject(ClipboardChannel.readLine(in));
            byte[] clientHello = ScreenKeys.base64UrlDecode(MiniJson.string(hello, "client_hello", ""));
            KeyPair server = LiveScreenProtocol.generateKeyPair();
            byte[] pubNonce = LiveScreenProtocol.concat(LiveScreenProtocol.encodePoint((ECPublicKey) server.getPublic()),
                    LiveScreenProtocol.randomBytes(32));
            byte[] transcript = LiveScreenProtocol.transcript(clientHello, pubNonce);
            byte[] serverHello = LiveScreenProtocol.concat(pubNonce,
                    LiveScreenProtocol.handshakeMac(workPsk, "server finished\u0000", transcript));
            line("{\"server_hello\":\"" + ScreenKeys.base64Url(serverHello) + "\"}");
            KeyAgreement agreement = KeyAgreement.getInstance("ECDH");
            agreement.init(server.getPrivate());
            agreement.doPhase(LiveScreenProtocol.decodePoint(Arrays.copyOf(clientHello, 65),
                    ((ECPublicKey) server.getPublic()).getParams()), true);
            byte[] prk = ScreenKeys.hkdfExtract(transcript, LiveScreenProtocol.concat(agreement.generateSecret(), workPsk));
            byte[] c2s = ScreenKeys.hkdfExpand(prk, "DeskFerry c2s".getBytes(StandardCharsets.UTF_8), 32);
            byte[] s2c = ScreenKeys.hkdfExpand(prk, "DeskFerry s2c".getBytes(StandardCharsets.UTF_8), 32);
            send = new LiveScreenProtocol.RecordCipher(s2c);
            receive = new LiveScreenProtocol.RecordCipher(c2s);
            byte[] finish = read();
            assertEquals(LiveScreenProtocol.REC_FINISH, finish[0]);
            assertArrayEquals(LiveScreenProtocol.handshakeMac(workPsk, "client finished\u0000", transcript),
                    Arrays.copyOfRange(finish, 1, finish.length));
        }

        void line(String text) {
            toClient.write(ByteString.encodeUtf8(text + "\n"));
        }

        byte[] read() throws IOException {
            return receive.read(in);
        }

        Map<String, Object> readJson() throws IOException {
            byte[] record = read();
            assertEquals(LiveScreenProtocol.REC_JSON, record[0]);
            return MiniJson.parseObject(new String(record, 1, record.length - 1, StandardCharsets.UTF_8));
        }

        void record(byte type, byte[] payload) throws IOException {
            toClient.write(ByteString.of(send.seal(type, payload)));
        }

        void json(String text) throws IOException {
            record(LiveScreenProtocol.REC_JSON, text.getBytes(StandardCharsets.UTF_8));
        }

        void data(long id, byte[] data, int offset, int length) throws IOException {
            byte[] rec = ClipboardAssemblyTest.record(id, data, offset, length);
            record(LiveScreenProtocol.REC_CLIPBOARD, Arrays.copyOfRange(rec, 1, rec.length));
        }
    }

    @Before
    public void setUp() throws IOException {
        root = Files.createTempDirectory("deskferry-clipchannel").toFile();
        workRoot = Files.createTempDirectory("deskferry-clipchannel-work").toFile();
        toClient = new ScreenViewerActivity.StreamPipe();
        toWork = new ScreenViewerActivity.StreamPipe();
        events = new Events();
    }

    @After
    public void tearDown() throws InterruptedException {
        if (channel != null) channel.close();
        toClient.close();
        toWork.close();
        if (clientThread != null) clientThread.join(5000);
        ClipboardAssembly.deleteTree(root);
        ClipboardAssembly.deleteTree(workRoot);
    }

    private void startClient(byte[] key, boolean syncOn, ClipboardAssembly receiver, ClipboardChannel.Clock clock) {
        channel = new ClipboardChannel(key, TOKEN, toClient, data -> toWork.write(ByteString.of(data)), receiver, events, clock);
        clientThread = new Thread(() -> {
            try {
                channel.run(syncOn);
            } catch (Throwable error) {
                clientError.set(error);
            }
            toWork.close(); // the relay stream ends with the channel
            events.queue.add(new Object[]{"ended"});
        });
        clientThread.setDaemon(true);
        clientThread.start();
    }

    private ClipboardAssembly receiver() {
        return new ClipboardAssembly(root, dir -> Long.MAX_VALUE / 2, Long.MAX_VALUE);
    }

    private FakeWork open(boolean syncOn) throws Exception {
        startClient(psk, syncOn, receiver(), System::currentTimeMillis);
        FakeWork work = new FakeWork();
        work.handshake(psk);
        events.next("opened");
        return work;
    }

    @Test
    public void helloLineCarriesProtocolTokenAndClientHello() throws Exception {
        FakeWork work = open(true);
        assertEquals("deskferry-clipboard/1", MiniJson.string(work.hello, "protocol", ""));
        assertEquals(TOKEN, MiniJson.string(work.hello, "token", ""));
        assertEquals(97, ScreenKeys.base64UrlDecode(MiniJson.string(work.hello, "client_hello", "")).length);
        assertTrue(channel.isOpen());
    }

    @Test
    public void syncOffIsSentOnANewChannelAndPingsAreAnswered() throws Exception {
        FakeWork work = open(false);
        Map<String, Object> sync = work.readJson();
        assertEquals("sync", MiniJson.string(sync, "type", ""));
        assertFalse(MiniJson.bool(sync, "enable", true));
        work.record(LiveScreenProtocol.REC_PING, new byte[]{1, 2, 3, 4, 5, 6, 7, 8});
        byte[] pong = work.read();
        assertEquals(LiveScreenProtocol.REC_PONG, pong[0]);
        assertArrayEquals(new byte[]{1, 2, 3, 4, 5, 6, 7, 8}, Arrays.copyOfRange(pong, 1, pong.length));
        channel.setSync(true);
        assertTrue(MiniJson.bool(work.readJson(), "enable", false));
    }

    @Test
    public void errorReplyFailsTheChannel() throws Exception {
        startClient(psk, true, receiver(), System::currentTimeMillis);
        FakeWork work = new FakeWork();
        ClipboardChannel.readLine(work.in);
        work.line("{\"error\":\"bad_request: unknown screen session\"}");
        events.next("ended");
        assertNotNull(clientError.get());
        assertEquals("bad_request: unknown screen session", clientError.get().getMessage());
    }

    @Test
    public void wrongRoomPasswordIsDetected() throws Exception {
        startClient(psk, true, receiver(), System::currentTimeMillis);
        FakeWork work = new FakeWork();
        byte[] other = ScreenKeys.decodeScreenKey(ScreenKeys.deriveScreenKey("room", "other"));
        try {
            work.handshake(other);
        } catch (IOException expected) {
            // The client gives up before its finish.
        }
        events.next("ended");
        assertTrue(clientError.get() instanceof LiveScreenProtocol.PasswordMismatchException);
    }

    @Test
    public void endOfStreamEndsTheChannelQuietly() throws Exception {
        open(true);
        toClient.close();
        events.next("ended");
        assertNull(clientError.get());
        assertFalse(channel.isOpen());
    }

    @Test
    public void receivesACopyFromTheWorkPcWithFilesOnDisk() throws Exception {
        FakeWork work = open(true);
        byte[] text = "hi".getBytes(StandardCharsets.UTF_8);
        byte[] file = new byte[ClipboardChannel.CHUNK + 1000];
        for (int i = 0; i < file.length; i++) file[i] = (byte) (i * 13);
        work.json("{\"type\":\"clipboard\",\"clipboard\":{\"id\":7,\"items\":[{\"format\":\"text/plain\",\"size\":2}],"
                + "\"files\":[{\"path\":\"Reports\",\"dir\":true,\"size\":0},{\"path\":\"Reports/\\u5831\\u544a.bin\",\"size\":"
                + file.length + "}],\"omitted\":[\"windows:Embed Source (12 MB)\"]}}");
        byte[] all = ClipboardAssemblyTest.concat(text, file);
        for (int offset = 0; offset < all.length; offset += ClipboardChannel.CHUNK) {
            work.data(7, all, offset, Math.min(ClipboardChannel.CHUNK, all.length - offset));
        }
        ClipboardAssembly.Copy copy = (ClipboardAssembly.Copy) events.next("received")[1];
        assertEquals("hi", copy.text);
        assertEquals("Reports/報告.bin", copy.files.get(1).path);
        assertArrayEquals(file, Files.readAllBytes(copy.files.get(1).file.toPath()));
        assertEquals(Collections.singletonList("windows:Embed Source (12 MB)"), copy.omitted);
    }

    @Test
    public void badCopyIsReportedAndTheChannelGoesOn() throws Exception {
        FakeWork work = open(true);
        work.json("{\"type\":\"clipboard\",\"clipboard\":{\"id\":1,\"files\":[{\"path\":\"C:evil\",\"size\":1}]}}");
        Object[] failed = events.next("receiveFailed");
        assertEquals("1 file", failed[1]);
        assertTrue(((String) failed[2]).contains("unsafe"));
        work.data(1, new byte[]{1}, 0, 1); // ignored: no such copy
        work.json("{\"type\":\"clipboard\",\"clipboard\":{\"id\":2,\"items\":[{\"format\":\"text/plain\",\"size\":2}]}}");
        work.data(2, "ok".getBytes(StandardCharsets.UTF_8), 0, 2);
        assertEquals("ok", ((ClipboardAssembly.Copy) events.next("received")[1]).text);
    }

    @Test
    public void diskFullCopyIsRefusedLocally() throws Exception {
        startClient(psk, true, new ClipboardAssembly(root, dir -> 70L << 20, Long.MAX_VALUE), System::currentTimeMillis);
        FakeWork work = new FakeWork();
        work.handshake(psk);
        events.next("opened");
        work.json("{\"type\":\"clipboard\",\"clipboard\":{\"id\":3,\"files\":[{\"path\":\"big.iso\",\"size\":" + (7L << 20) + "}]}}");
        Object[] failed = events.next("receiveFailed");
        assertTrue((String) failed[2], ((String) failed[2]).startsWith("not enough storage"));
        String[] left = root.list();
        assertTrue(left == null || left.length == 0);
    }

    @Test
    public void newerCopyFromTheWorkPcReplacesAPartialOne() throws Exception {
        FakeWork work = open(true);
        work.json("{\"type\":\"clipboard\",\"clipboard\":{\"id\":1,\"files\":[{\"path\":\"a.bin\",\"size\":100}]}}");
        work.data(1, new byte[50], 0, 50);
        work.json("{\"type\":\"clipboard\",\"clipboard\":{\"id\":2,\"items\":[{\"format\":\"text/plain\",\"size\":3}]}}");
        work.data(1, new byte[50], 0, 50);
        work.data(2, "new".getBytes(StandardCharsets.UTF_8), 0, 3);
        ClipboardAssembly.Copy copy = (ClipboardAssembly.Copy) events.next("received")[1];
        assertEquals(2, copy.id);
        assertTrue(copy.files.isEmpty());
        String[] left = root.list();
        assertTrue(left == null || left.length == 0);
    }

    /** Collects a copy the client sends, with a receiver like the Work PC's. */
    private ClipboardAssembly.Copy receiveOnWork(FakeWork work) throws IOException {
        ClipboardAssembly workReceiver = new ClipboardAssembly(workRoot, dir -> Long.MAX_VALUE / 2, Long.MAX_VALUE);
        Map<String, Object> message = work.readJson();
        assertEquals("clipboard", MiniJson.string(message, "type", ""));
        ClipboardAssembly.Copy copy = workReceiver.start(ClipboardChannel.parseHeader(MiniJson.object(message, "clipboard")));
        while (copy == null) {
            byte[] record = work.read();
            assertEquals(LiveScreenProtocol.REC_CLIPBOARD, record[0]);
            assertTrue(record.length - 5 <= ClipboardChannel.CHUNK);
            copy = workReceiver.add(record, 1, record.length - 1);
        }
        return copy;
    }

    @Test
    public void sendsACopyStreamingItsFiles() throws Exception {
        FakeWork work = open(true);
        byte[] big = new byte[3 * ClipboardChannel.CHUNK + 17];
        for (int i = 0; i < big.length; i++) big[i] = (byte) (i * 31);
        ClipboardChannel.Outgoing copy = new ClipboardChannel.Outgoing();
        copy.items.add(new ClipboardChannel.Outgoing.Item("text/plain", "hello".getBytes(StandardCharsets.UTF_8)));
        copy.items.add(new ClipboardChannel.Outgoing.Item("text/html", "<b>hello</b>".getBytes(StandardCharsets.UTF_8)));
        copy.files.add(new ClipboardChannel.Outgoing.File("photo.jpg", false, big.length, () -> new ByteArrayInputStream(big)));
        copy.files.add(new ClipboardChannel.Outgoing.File("empty.txt", false, 0, () -> new ByteArrayInputStream(new byte[0])));
        AtomicReference<Boolean> sent = new AtomicReference<>();
        Thread sender = new Thread(() -> {
            try {
                sent.set(channel.send(copy, () -> true));
            } catch (IOException ex) {
                clientError.set(ex);
            }
        });
        sender.start();
        ClipboardAssembly.Copy received = receiveOnWork(work);
        sender.join(5000);
        assertEquals(Boolean.TRUE, sent.get());
        assertEquals("hello", received.text);
        assertEquals("<b>hello</b>", received.html);
        assertArrayEquals(big, Files.readAllBytes(received.files.get(0).file.toPath()));
        assertEquals(0, received.files.get(1).file.length());
        work.json("{\"type\":\"applied\",\"id\":1,\"summary\":\"formatted text and 2 files\"}");
        assertEquals("formatted text and 2 files", events.next("applied")[1]);
    }

    @Test
    public void unreadableOrShrunkFilesArePaddedToTheirAnnouncedSize() throws Exception {
        FakeWork work = open(true);
        ClipboardChannel.Outgoing copy = new ClipboardChannel.Outgoing();
        copy.files.add(new ClipboardChannel.Outgoing.File("gone.bin", false, 10, () -> {
            throw new IOException("revoked");
        }));
        copy.files.add(new ClipboardChannel.Outgoing.File("short.bin", false, 6, () -> new ByteArrayInputStream(new byte[]{9, 9})));
        Thread sender = new Thread(() -> {
            try {
                channel.send(copy, () -> true);
            } catch (IOException ex) {
                clientError.set(ex);
            }
        });
        sender.start();
        ClipboardAssembly.Copy received = receiveOnWork(work);
        sender.join(5000);
        assertArrayEquals(new byte[10], Files.readAllBytes(received.files.get(0).file.toPath()));
        assertArrayEquals(new byte[]{9, 9, 0, 0, 0, 0}, Files.readAllBytes(received.files.get(1).file.toPath()));
        work.json("{\"type\":\"failed\",\"id\":1,\"error\":\"control_not_enabled: take control before syncing the clipboard\"}");
        Object[] failed = events.next("failed");
        assertEquals("2 files", failed[1]);
        assertTrue(((String) failed[2]).startsWith("control_not_enabled"));
    }

    @Test
    public void replacedCopyStopsSending() throws Exception {
        FakeWork work = open(true);
        byte[] big = new byte[4 * ClipboardChannel.CHUNK];
        AtomicLong chunks = new AtomicLong();
        ClipboardChannel.Outgoing copy = new ClipboardChannel.Outgoing();
        copy.files.add(new ClipboardChannel.Outgoing.File("big.bin", false, big.length, () -> new ByteArrayInputStream(big)));
        // Current for the header and two chunks, then a newer copy takes over.
        boolean finished = channel.send(copy, () -> chunks.incrementAndGet() <= 2);
        assertFalse(finished);
        assertEquals("clipboard", MiniJson.string(work.readJson(), "type", ""));
        assertEquals(LiveScreenProtocol.REC_CLIPBOARD, work.read()[0]);
        assertEquals(LiveScreenProtocol.REC_CLIPBOARD, work.read()[0]);
        // Nothing more of that copy: the next record is the next copy's header.
        ClipboardChannel.Outgoing next = new ClipboardChannel.Outgoing();
        next.items.add(new ClipboardChannel.Outgoing.Item("text/plain", "x".getBytes(StandardCharsets.UTF_8)));
        assertTrue(channel.send(next, () -> true));
        Map<String, Object> header = work.readJson();
        assertEquals(2, MiniJson.number(MiniJson.object(header, "clipboard"), "id", -1));
    }

    @Test
    public void sendingNeedsAnOpenChannel() throws Exception {
        channel = new ClipboardChannel(psk, TOKEN, toClient, data -> { }, receiver(), events, System::currentTimeMillis);
        try {
            channel.send(new ClipboardChannel.Outgoing(), () -> true);
            fail("sent before the handshake");
        } catch (IOException expected) {
            assertTrue(expected.getMessage().contains("not open"));
        }
    }

    @Test
    public void progressStartsAfterOneSecondThenEveryHalfSecond() {
        AtomicLong now = new AtomicLong(10_000);
        ClipboardChannel.ProgressMeter meter = new ClipboardChannel.ProgressMeter(now::get);
        assertFalse(meter.due());
        now.addAndGet(999);
        assertFalse(meter.due());
        assertFalse(meter.shown());
        now.addAndGet(1);
        assertTrue(meter.due());
        assertTrue(meter.shown());
        now.addAndGet(499);
        assertFalse(meter.due());
        now.addAndGet(1);
        assertTrue(meter.due());
        assertFalse(meter.due());
        now.addAndGet(5000);
        assertTrue(meter.due());
    }

    @Test
    public void slowTransfersReportProgressBothWays() throws Exception {
        // Every clock reading moves 300 ms on, so a transfer of several records runs for seconds.
        AtomicLong now = new AtomicLong();
        ClipboardChannel.Clock clock = () -> now.addAndGet(300);
        startClient(psk, true, receiver(), clock);
        FakeWork work = new FakeWork();
        work.handshake(psk);
        events.next("opened");

        int size = 8 * 1024;
        work.json("{\"type\":\"clipboard\",\"clipboard\":{\"id\":5,\"files\":[{\"path\":\"a.bin\",\"size\":" + size + "}]}}");
        for (int offset = 0; offset < size; offset += 1024) work.data(5, new byte[1024], 0, 1024);
        List<Object[]> progress = new ArrayList<>();
        while (true) {
            Object[] event = events.queue.poll(10, TimeUnit.SECONDS);
            assertNotNull(event);
            if ("received".equals(event[0])) break;
            assertEquals("progress", event[0]);
            progress.add(event);
        }
        assertFalse("no incoming progress", progress.isEmpty());
        for (Object[] event : progress) {
            assertEquals(Boolean.FALSE, event[1]);
            assertEquals("1 file", event[2]);
            assertEquals((long) size, event[4]);
            assertTrue((Long) event[3] > 0 && (Long) event[3] < size);
        }

        ClipboardChannel.Outgoing copy = new ClipboardChannel.Outgoing();
        byte[] big = new byte[6 * ClipboardChannel.CHUNK];
        copy.files.add(new ClipboardChannel.Outgoing.File("b.bin", false, big.length, () -> new ByteArrayInputStream(big)));
        Thread sender = new Thread(() -> {
            try {
                channel.send(copy, () -> true);
            } catch (IOException ex) {
                clientError.set(ex);
            }
        });
        sender.start();
        receiveOnWork(work);
        sender.join(5000);
        Object[] outgoing = events.next("progress");
        assertEquals(Boolean.TRUE, outgoing[1]);
        assertEquals((long) big.length, outgoing[4]);
    }

    @Test
    public void headerMessagesRoundTrip() throws IOException {
        ClipboardAssembly.Header header = ClipboardAssemblyTest.header(9,
                Collections.singletonList(ClipboardAssembly.Part.item("text/plain", 5)),
                java.util.Arrays.asList(ClipboardAssembly.Part.folder("D"), ClipboardAssembly.Part.file("D/\"q\".txt", 1L << 40)),
                "note");
        String json = MiniJson.write(ClipboardChannel.headerMessage(header));
        ClipboardAssembly.Header parsed = ClipboardChannel.parseHeader(MiniJson.object(MiniJson.parseObject(json), "clipboard"));
        assertEquals(9, parsed.id);
        assertEquals("text/plain", parsed.items.get(0).format);
        assertEquals(5, parsed.items.get(0).size);
        assertTrue(parsed.files.get(0).dir);
        assertEquals("D/\"q\".txt", parsed.files.get(1).path);
        assertEquals(1L << 40, parsed.files.get(1).size);
        assertEquals(Collections.singletonList("note"), parsed.omitted);
    }

    @Test
    public void readLineLimitsLength() {
        byte[] longLine = new byte[9000];
        Arrays.fill(longLine, (byte) 'a');
        try {
            ClipboardChannel.readLine(new DataInputStream(new ByteArrayInputStream(longLine)));
            fail("read an endless line");
        } catch (IOException expected) {
            assertTrue(expected.getMessage().contains("too long"));
        }
    }

}
