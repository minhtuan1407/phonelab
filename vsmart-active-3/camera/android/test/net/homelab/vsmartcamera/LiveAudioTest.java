package net.homelab.vsmartcamera;

import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.nio.ByteBuffer;
import java.nio.charset.StandardCharsets;
import java.util.Arrays;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicLong;
import java.util.function.BooleanSupplier;

/** Exercises the authenticated byte stream, real audio worker and real lease decisions. */
public final class LiveAudioTest {
    private static final String TOKEN = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff";
    private static final String OWNER = "0123456789abcdef", OTHER = "bbbbbbbbbbbbbbbb", NEXT = "cccccccccccccccc";

    private static void check(boolean value, String reason) {
        if (!value) throw new AssertionError(reason);
    }

    private static void await(BooleanSupplier condition) throws Exception {
        long until = System.nanoTime() + TimeUnit.SECONDS.toNanos(2);
        while (!condition.getAsBoolean()) {
            if (System.nanoTime() >= until) throw new AssertionError("Timed out waiting for device state");
            Thread.sleep(5);
        }
    }

    private static final class Devices implements LiveAudio.Devices {
        final AtomicInteger captureBlocks = new AtomicInteger();
        volatile boolean recording, playing, permission = true, stallOutput, holdPlayback;
        volatile boolean routeKnown = true, earlySpeech;
        volatile int earlyFrames;
        volatile int writeLimit = 1;
        volatile int micOpens, speakerOpens, writeAttempts, written, lastSample;
        volatile boolean failCallMic, communicationMic;
        volatile long micVersion;
        volatile boolean micConfirmed = true, rerouteAfterRead, silenceAfterRead, silenced;
        volatile int emptyReads, readyDrains, readLimit = 3200, sample = 0x1234;

        public boolean canRecord() { return permission; }
        public LiveAudio.Microphone openMicrophone(boolean call) {
            check(!recording && (call || !playing), "legacy microphone opened during playback");
            if (call && failCallMic) throw new IllegalStateException("call input unavailable");
            communicationMic = call;
            recording = true;
            ++micOpens;
            return new LiveAudio.Microphone() {
                public long routeVersion() { return micVersion; }
                public boolean confirmed() {
                    if (silenced) throw new IllegalStateException("Android silenced this microphone");
                    return micConfirmed;
                }
                public int read(short[] out, int offset) {
                    check(recording, "read after close");
                    if (captureBlocks.get() == 0) {
                        ++emptyReads;
                        if (micConfirmed) ++readyDrains;
                        return 0;
                    }
                    int count = Math.min(readLimit, out.length - offset);
                    Arrays.fill(out, offset, offset + count, (short)sample);
                    if (offset + count == out.length) out[out.length - 1] = Short.MIN_VALUE;
                    if (rerouteAfterRead) { micVersion++; rerouteAfterRead = false; }
                    if (silenceAfterRead) { silenced = true; silenceAfterRead = false; }
                    captureBlocks.decrementAndGet();
                    return count;
                }
                public void close() { recording = false; }
            };
        }
        public LiveAudio.Speaker openSpeaker() {
            check(!playing && !recording, "speaker must release previous microphone before playback");
            playing = true;
            ++speakerOpens;
            written = 0;
            return new LiveAudio.Speaker() {
                public int write(short[] data, int offset) {
                    ++writeAttempts;
                    if (stallOutput) return 0;
                    int count = Math.min(writeLimit, data.length - offset);
                    if (!routeKnown) {
                        for (int i = offset; i < offset + count; ++i) if (data[i] != 0) earlySpeech = true;
                        earlyFrames += count;
                    }
                    lastSample = data[offset + count - 1];
                    written += count;
                    return count;
                }
                public long playedFrames() { return holdPlayback ? 0 : written; }
                public String route() { return routeKnown ? "speaker" : "pending"; }
                public void finish(boolean pendingSpeech) { }
                public void close() { playing = false; }
            };
        }
    }

    private static final class Fixture implements AutoCloseable {
        final AtomicLong timeOffset = new AtomicLong();
        final AtomicBoolean safe = new AtomicBoolean(true);
        final Devices devices = new Devices();
        final LiveAudio audio = new LiveAudio(devices, safe::get,
                () -> TimeUnit.NANOSECONDS.toMillis(System.nanoTime()) + timeOffset.get());
        final CameraBroker broker = new CameraBroker(command -> {
            // Exercise command-specific response caps with the same large reply.
            byte[] large = new byte[3 << 20];
            large[0] = large[large.length - 2] = (byte)0xff;
            large[1] = (byte)0xd8;
            large[large.length - 1] = (byte)0xd9;
            return new CameraBroker.Reply(200, large);
        }, audio, TOKEN);

        CameraBroker.Reply exchange(String token, String command, byte... data) {
            try {
                ByteArrayOutputStream request = new ByteArrayOutputStream();
                request.write(("TOKEN " + token + "\n" + command + "\n").getBytes(StandardCharsets.US_ASCII));
                request.write(data);
                ByteArrayOutputStream reply = new ByteArrayOutputStream();
                broker.serve(new ByteArrayInputStream(request.toByteArray()), reply);
                byte[] wire = reply.toByteArray();
                int end = 0;
                while (end < wire.length && wire[end] != '\n') end++;
                String[] fields = new String(wire, 0, end, StandardCharsets.US_ASCII).split(" ");
                check(fields.length == 2 && Integer.parseInt(fields[1]) == wire.length - end - 1, "framing");
                return new CameraBroker.Reply(Integer.parseInt(fields[0]), Arrays.copyOfRange(wire, end + 1, wire.length));
            } catch (Exception e) {
                throw new AssertionError(e);
            }
        }
        CameraBroker.Reply send(String command, byte... data) { return exchange(TOKEN, command, data); }
        void status(int expected, String command, byte... data) {
            CameraBroker.Reply reply = send(command, data);
            check(reply.status == expected, command + " returned " + reply.status + ", wanted " + expected);
        }
        public void close() { broker.close(); audio.close(); }
    }

    private static long cursor(CameraBroker.Reply block) {
        check(block.status == 200 && block.body.length == 6404, "expected one live PCM chunk");
        check(block.body[4] == 0x34 && block.body[5] == 0x12, "little-endian first sample");
        check(block.body[6402] == 0 && block.body[6403] == (byte)0x80, "signed final sample");
        long cursor = Integer.toUnsignedLong(ByteBuffer.wrap(block.body).getInt());
        check(cursor != 0, "reserved cursor");
        return cursor;
    }

    private static void protocol() {
        try (Fixture f = new Fixture()) {
            check(f.exchange("wrong", "LISTEN 0").status == 403, "microphone access requires token");
            check(f.exchange("wrong", "TALKSTART " + OWNER).status == 403, "speaker access requires token");
            check(f.exchange("wrong", "CALLSTART " + OWNER).status == 403, "call access requires token");
            check(f.exchange("wrong", "CALLLISTEN " + OWNER + " 0").status == 403, "call input requires token");
            for (String invalid : new String[]{"LISTEN", "LISTEN -1", "LISTEN 4294967296", "LISTEN 1 1",
                    "CALLSTART", "CALLSTART 0123456789abcdeF", "CALLSTART " + OWNER + " 0",
                    "CALLLISTEN " + OWNER, "CALLLISTEN other 0", "CALLLISTEN " + OWNER + " 4294967296",
                    "CALLLISTEN " + OWNER + " 0 1",
                    "talkstart " + OWNER, "TALKSTART 1234", "TALKSTART 0123456789abcdeF",
                    "TALKSTOP " + OWNER + " ", "TALKDATA " + OWNER + " 3", "TALKDATA " + OWNER + " 12802",
                    "TALKDATA " + OWNER + " -2", "TALKDATA " + OWNER + " 0", "TALKDATA " + OWNER + " 2 4"}) {
                f.status(400, invalid);
            }
            f.status(400, "TALKDATA " + OWNER + " 2", (byte)1);
            f.status(409, "TALKDATA " + OWNER + " 2", (byte)1, (byte)2);
            check(!f.devices.recording && !f.devices.playing, "invalid commands did not open audio devices");
            f.status(200, "FRAME 0 0");
            f.status(503, "STATUS");
        }
    }

    private static void listenAndTalk() throws Exception {
        try (Fixture f = new Fixture()) {
            CompletableFuture<CameraBroker.Reply> first = CompletableFuture.supplyAsync(() -> f.send("LISTEN 0"));
            await(() -> f.devices.readyDrains > 0);
            f.devices.captureBlocks.incrementAndGet();
            long firstSeq = cursor(first.get(2, TimeUnit.SECONDS));
            CompletableFuture<CameraBroker.Reply> second = CompletableFuture.supplyAsync(() -> f.send("LISTEN " + firstSeq));
            f.devices.captureBlocks.incrementAndGet();
            CameraBroker.Reply a = second.get(2, TimeUnit.SECONDS), b = f.send("LISTEN " + firstSeq);
            check(cursor(a) == firstSeq + 1 && Arrays.equals(a.body, b.body) && f.devices.micOpens == 1,
                    "two viewers get the same next microphone samples");
            CompletableFuture<CameraBroker.Reply> waiting = CompletableFuture.supplyAsync(() -> f.send("LISTEN " + cursor(a)));
            f.status(200, "TALKSTART " + OWNER);
            check(waiting.get(2, TimeUnit.SECONDS).status == 409 && !f.devices.recording, "talk cancels hearing");
            f.status(409, "LISTEN 0");
            f.status(409, "CALLLISTEN " + OWNER + " 0");
            f.status(409, "CALLSTART " + OWNER);
            f.status(409, "TALKSTART " + OTHER);
            f.status(409, "TALKSTOP " + OTHER);
            f.status(409, "TALKDATA " + OTHER + " 2", (byte)1, (byte)2);
            byte[] pcm = {10, 0, 0, (byte)0x80};
            CameraBroker.Reply data = f.send("TALKDATA " + OWNER + " 4", pcm);
            check(data.status == 200 && f.devices.written == 2 && f.devices.lastSample == -32768, "whole LE chunk written");
            check(new String(data.body, StandardCharsets.UTF_8).contains("\"route\":\"speaker\""), "reported speaker route");
            f.status(200, "TALKSTOP " + OWNER);
            check(!f.devices.playing, "explicit stop releases the speaker");
            f.status(409, "TALKDATA " + OWNER + " 4", pcm);
            f.status(409, "TALKSTART " + OTHER); // Its STOP arrived while OWNER held the speaker.
            f.status(200, "TALKSTART " + NEXT);
            f.status(409, "TALKDATA " + OWNER + " 4", pcm);
            f.timeOffset.addAndGet(1900);
            await(() -> !f.devices.playing);
            f.status(409, "TALKDATA " + NEXT + " 4", pcm);
        }
    }

    private static long callFrame(Fixture f, long after) throws Exception {
        f.devices.captureBlocks.incrementAndGet();
        await(() -> f.devices.captureBlocks.get() == 0);
        return cursor(f.send("CALLLISTEN " + OWNER + " " + after));
    }

    private static void startCall(Fixture f) throws Exception {
        f.status(200, "CALLSTART " + OWNER);
        await(() -> f.devices.readyDrains > 0);
        check(f.devices.playing && f.devices.recording && f.devices.communicationMic,
                "call opens speaker and communication microphone together");
    }

    private static void archiveExpiry() throws Exception {
        try (Fixture f = new Fixture()) {
            AtomicInteger blocks = new AtomicInteger();
            f.audio.renewArchive(bytes -> blocks.incrementAndGet());
            await(() -> f.devices.readyDrains > 0);
            f.devices.captureBlocks.incrementAndGet();
            await(() -> blocks.get() == 1);
            f.timeOffset.addAndGet(1600);
            await(() -> !f.devices.recording);
            check(!f.devices.playing, "an expired recorder leaves neither microphone nor speaker active");
        }
        try (Fixture f = new Fixture()) {
            startCall(f);
            AtomicInteger blocks = new AtomicInteger();
            f.audio.renewArchive(bytes -> blocks.incrementAndGet());
            long seq = callFrame(f, 4294967295L);
            check(blocks.get() == 1, "recording receives the current call input while enabled");
            for (int i = 0; i < 4; ++i) {
                f.timeOffset.addAndGet(410);
                seq = callFrame(f, seq);
            }
            int afterExpiry = blocks.get();
            callFrame(f, seq);
            check(blocks.get() == afterExpiry, "a live call cannot renew the recorder");
            check(f.devices.recording && f.devices.playing && f.devices.micOpens == 1,
                    "the same live call survives recorder expiry");
        }
    }

    private static void duplexOwnership() throws Exception {
        try (Fixture f = new Fixture()) {
            f.status(409, "CALLLISTEN " + OWNER + " 0");
            CompletableFuture<CameraBroker.Reply> previous = CompletableFuture.supplyAsync(() -> f.send("LISTEN 0"));
            await(() -> f.devices.readyDrains > 0);
            int oldDrains = f.devices.readyDrains;
            f.status(200, "CALLSTART " + OWNER);
            check(previous.get(2, TimeUnit.SECONDS).status == 409, "call ends any previous room listener");
            await(() -> f.devices.readyDrains > oldDrains);
            f.status(200, "CALLSTART " + OWNER);
            check(f.devices.micOpens == 2 && f.devices.speakerOpens == 1 && f.devices.communicationMic,
                    "duplicate call start keeps the same communication devices");
            f.status(409, "LISTEN 0");
            f.status(409, "CALLLISTEN " + OTHER + " 0");
            f.status(409, "CALLSTART " + OTHER);
            f.status(409, "TALKSTART " + OWNER);
            f.status(409, "TALKDATA " + OTHER + " 2", (byte)1, (byte)2);
            f.status(409, "TALKSTOP " + OTHER);

            f.devices.stallOutput = true;
            CompletableFuture<CameraBroker.Reply> writing = CompletableFuture.supplyAsync(
                    () -> f.send("TALKDATA " + OWNER + " 2", (byte)0x42, (byte)0x11));
            await(() -> f.devices.writeAttempts > 0);
            long seq = callFrame(f, 4294967295L);
            check(!writing.isDone() && f.devices.playing && f.devices.recording,
                    "room frames reach the holder while its speaker write is in progress");
            f.devices.stallOutput = false;
            check(writing.get(2, TimeUnit.SECONDS).status == 200 && f.devices.lastSample == 0x1142,
                    "the same holder's speech reaches the speaker while capture stays open");
            CompletableFuture<CameraBroker.Reply> hearing = CompletableFuture.supplyAsync(
                    () -> f.send("CALLLISTEN " + OWNER + " " + seq));
            f.status(200, "TALKSTOP " + OWNER);
            check(hearing.get(2, TimeUnit.SECONDS).status == 409 && !f.devices.recording && !f.devices.playing,
                    "hangup releases both devices and closes the room stream");
            f.status(409, "CALLSTART " + OWNER);
            f.status(409, "TALKDATA " + OWNER + " 2", (byte)1, (byte)2);
            f.status(200, "TALKSTART " + NEXT);
        }
    }

    private static void callLeases() throws Exception {
        byte[] pcm = {1, 2};
        try (Fixture f = new Fixture()) {
            startCall(f);
            // The browser may take a few seconds to start its transports after reserving the call.
            for (int i = 0; i < 6; ++i) {
                f.timeOffset.addAndGet(500);
                f.devices.captureBlocks.incrementAndGet();
                await(() -> f.devices.captureBlocks.get() == 0);
            }
            long seq = callFrame(f, 4294967295L);
            for (int i = 0; i < 50; ++i) {
                f.timeOffset.addAndGet(610);
                f.status(200, "TALKDATA " + OWNER + " 2", pcm);
                seq = callFrame(f, seq);
            }
            check(f.timeOffset.get() > 30000 && f.devices.playing && f.devices.recording,
                    "traffic in both directions keeps the call up past the legacy turn limit");
            // Healthy receive traffic and duplicate starts cannot keep a lost upload alive.
            for (int i = 0; i < 4; ++i) {
                f.timeOffset.addAndGet(575);
                seq = callFrame(f, seq);
            }
            f.status(200, "CALLSTART " + OWNER);
            f.timeOffset.addAndGet(800);
            f.status(409, "CALLLISTEN " + OWNER + " " + seq);
            check(!f.devices.playing && !f.devices.recording, "lost upload releases both devices");
        }
        try (Fixture f = new Fixture()) {
            startCall(f);
            callFrame(f, 4294967295L);
            for (int i = 0; i < 4; ++i) {
                f.timeOffset.addAndGet(575);
                f.devices.captureBlocks.incrementAndGet();
                await(() -> f.devices.captureBlocks.get() == 0);
                f.status(200, "TALKDATA " + OWNER + " 2", pcm);
            }
            f.timeOffset.addAndGet(800);
            f.status(409, "TALKDATA " + OWNER + " 2", pcm);
            check(!f.devices.playing && !f.devices.recording, "lost download releases both devices");
        }
        try (Fixture f = new Fixture()) {
            startCall(f);
            f.timeOffset.addAndGet(5100);
            await(() -> !f.devices.recording && !f.devices.playing);
            f.status(409, "CALLLISTEN " + OWNER + " 0");
        }
    }

    private static void callFailures() throws Exception {
        try (Fixture f = new Fixture()) {
            f.devices.permission = false;
            f.status(503, "CALLSTART " + OWNER);
            check(f.devices.speakerOpens == 0, "mic permission required before reserving speaker");
            f.devices.permission = true;
            f.devices.failCallMic = true;
            f.status(503, "CALLSTART " + NEXT);
            check(f.devices.speakerOpens == 1 && !f.devices.playing && !f.devices.recording,
                    "failure opening the second device releases the first");
            f.status(409, "CALLLISTEN " + NEXT + " 0");
            f.status(409, "TALKDATA " + NEXT + " 2", (byte)1, (byte)2);
            f.devices.failCallMic = false;
            f.status(200, "CALLSTART " + OTHER);
        }
        try (Fixture f = new Fixture()) {
            startCall(f);
            f.devices.stallOutput = true;
            CompletableFuture<CameraBroker.Reply> writing = CompletableFuture.supplyAsync(
                    () -> f.send("TALKDATA " + OWNER + " 2", (byte)1, (byte)2));
            await(() -> f.devices.writeAttempts > 0);
            CompletableFuture<CameraBroker.Reply> hearing = CompletableFuture.supplyAsync(
                    () -> f.send("CALLLISTEN " + OWNER + " 0"));
            f.safe.set(false);
            check(writing.get(2, TimeUnit.SECONDS).status == 503 && hearing.get(2, TimeUnit.SECONDS).status == 503 &&
                    !f.devices.playing && !f.devices.recording, "thermal loss closes both streams and devices");
        }
        try (Fixture f = new Fixture()) {
            startCall(f);
            f.devices.silenceAfterRead = true;
            f.devices.captureBlocks.incrementAndGet();
            await(() -> !f.devices.recording && !f.devices.playing);
            f.status(409, "TALKDATA " + OWNER + " 2", (byte)1, (byte)2);
        }
    }

    private static void privacyAndFreshness() throws Exception {
        try (Fixture f = new Fixture()) {
            CompletableFuture<CameraBroker.Reply> first = CompletableFuture.supplyAsync(() -> f.send("LISTEN 4294967295"));
            await(() -> f.devices.readyDrains > 0);
            f.devices.captureBlocks.incrementAndGet();
            long previous = cursor(first.get(2, TimeUnit.SECONDS));
            f.timeOffset.addAndGet(1650);
            await(() -> !f.devices.recording);
            CompletableFuture<CameraBroker.Reply> reopened = CompletableFuture.supplyAsync(() -> f.send("LISTEN " + previous));
            await(() -> f.devices.recording);
            f.safe.set(false);
            check(reopened.get(2, TimeUnit.SECONDS).status == 503 && !f.devices.recording, "thermal loss ends capture");
            f.status(503, "TALKSTART " + OWNER);
            f.safe.set(true);
            f.devices.permission = false;
            f.status(503, "LISTEN 0");
            f.status(200, "TALKSTART " + OWNER); // Microphone permission is separate from speaker output.
            f.safe.set(false);
            await(() -> !f.devices.playing);
            f.status(503, "TALKDATA " + OWNER + " 2", (byte)1, (byte)2);
            f.safe.set(true);
            f.devices.permission = true;
            CompletableFuture<CameraBroker.Reply> fresh = CompletableFuture.supplyAsync(() -> f.send("LISTEN 0"));
            await(() -> f.devices.recording);
            f.devices.permission = false;
            check(fresh.get(2, TimeUnit.SECONDS).status == 503 && !f.devices.recording,
                    "permission revocation cancels pending capture");
        }
    }

    private static void interruptedPlayback() throws Exception {
        try (Fixture f = new Fixture()) {
            f.status(409, "TALKSTOP " + OTHER);
            f.status(409, "TALKSTART " + OTHER); // Cancelled before its delayed START arrived.
            f.status(200, "TALKSTART " + OWNER);
            f.devices.stallOutput = true;
            CompletableFuture<CameraBroker.Reply> blocked = CompletableFuture.supplyAsync(
                    () -> f.send("TALKDATA " + OWNER + " 2", (byte)1, (byte)2));
            await(() -> f.devices.writeAttempts > 0);
            f.status(409, "TALKDATA " + OWNER + " 2", (byte)3, (byte)4);
            f.status(200, "TALKSTOP " + OWNER);
            check(blocked.get(2, TimeUnit.SECONDS).status == 409 && !f.devices.playing && f.devices.written == 0,
                    "release cancels stalled output and drops its unsent samples");
            f.status(409, "TALKSTART " + OWNER); // A late START cannot resume that press.
            CompletableFuture<CameraBroker.Reply> waiting = CompletableFuture.supplyAsync(() -> f.send("LISTEN 0"));
            await(() -> f.devices.recording);
            f.audio.close();
            check(waiting.get(2, TimeUnit.SECONDS).status == 503 && !f.devices.recording, "service shutdown releases capture");
        }
    }

    private static void playbackDeadlines() throws Exception {
        byte[] pcm = new byte[12800];
        try (Fixture f = new Fixture()) {
            f.devices.writeLimit = 3200;
            f.devices.holdPlayback = true;
            f.status(200, "TALKSTART " + OWNER);
            f.status(400, "TALKDATA " + OWNER + " 12802", new byte[12802]);
            f.status(200, "TALKDATA " + OWNER + " 12800", pcm);
            check(f.devices.written == 6400 && f.devices.writeAttempts == 2,
                    "first 400 ms request reaches the speaker in two 200 ms writes");
            long before = System.nanoTime();
            f.status(200, "TALKSTOP " + OWNER);
            long elapsed = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - before);
            check(elapsed >= 390 && elapsed < 1000, "allow a 400 ms audio buffer to drain, elapsed " + elapsed);
        }
        try (Fixture f = new Fixture()) {
            f.status(200, "TALKSTART " + OWNER);
            f.devices.stallOutput = true;
            CompletableFuture<CameraBroker.Reply> pending = CompletableFuture.supplyAsync(
                    () -> f.send("TALKDATA " + OWNER + " 2", (byte)2, (byte)1));
            await(() -> f.devices.writeAttempts > 0);
            f.timeOffset.addAndGet(1000);
            f.devices.stallOutput = false;
            check(pending.get(2, TimeUnit.SECONDS).status == 200, "partial packet finished");
            f.timeOffset.addAndGet(800);
            f.status(200, "TALKDATA " + OWNER + " 2", (byte)1, (byte)2); // Lease renewed when packet finished.
        }
        try (Fixture f = new Fixture()) {
            f.status(200, "TALKSTART " + OWNER);
            for (int i = 0; i < 28; ++i) {
                f.timeOffset.addAndGet(1050);
                f.status(200, "TALKDATA " + OWNER + " 2", (byte)1, (byte)2);
            }
            f.timeOffset.addAndGet(750);
            f.status(409, "TALKDATA " + OWNER + " 2", (byte)1, (byte)2);
            check(!f.devices.playing, "30 second turn limit survives continuous successful writes");
        }
    }

    private static void waitForSpeakerRoute() throws Exception {
        try (Fixture f = new Fixture()) {
            f.devices.routeKnown = false;
            f.devices.writeLimit = 3200;
            f.status(200, "TALKSTART " + OWNER);
            CompletableFuture<CameraBroker.Reply> pending = CompletableFuture.supplyAsync(
                    () -> f.send("TALKDATA " + OWNER + " 2", (byte)0x34, (byte)0x12));
            await(() -> f.devices.earlyFrames > 0);
            check(!f.devices.earlySpeech && !pending.isDone(), "only silence can prime an unconfirmed speaker");
            f.devices.routeKnown = true;
            check(pending.get(2, TimeUnit.SECONDS).status == 200 && f.devices.lastSample == 0x1234,
                    "confirmed built-in route receives the waiting speech");
        }
    }

    private static void verifyCaptureRoute() throws Exception {
        try (Fixture f = new Fixture()) {
            f.devices.micConfirmed = false;
            f.devices.sample = 0x5555;
            f.devices.captureBlocks.set(1);
            CompletableFuture<CameraBroker.Reply> pending = CompletableFuture.supplyAsync(() -> f.send("LISTEN 0"));
            await(() -> f.devices.captureBlocks.get() == 0);
            check(!pending.isDone(), "startup samples from an unconfirmed input must stay private");
            f.devices.micConfirmed = true;
            await(() -> f.devices.readyDrains > 0);
            f.devices.readLimit = 1600;
            f.devices.captureBlocks.set(1);
            await(() -> f.devices.captureBlocks.get() == 0);
            int drained = f.devices.readyDrains;
            f.devices.rerouteAfterRead = true;
            f.devices.captureBlocks.set(1);
            await(() -> f.devices.readyDrains > drained && !f.devices.rerouteAfterRead);
            check(!pending.isDone(), "a route change during the final read discards the whole block");
            f.devices.sample = 0x1234;
            f.devices.captureBlocks.set(2);
            long seq = cursor(pending.get(2, TimeUnit.SECONDS));
            CompletableFuture<CameraBroker.Reply> next = CompletableFuture.supplyAsync(() -> f.send("LISTEN " + seq));
            f.devices.captureBlocks.set(1);
            await(() -> f.devices.captureBlocks.get() == 0);
            f.devices.silenceAfterRead = true;
            f.devices.captureBlocks.set(1);
            check(next.get(2, TimeUnit.SECONDS).status == 503 && !f.devices.recording,
                    "observed silencing before publication closes capture even before a route callback arrives");
        }
    }

    public static void main(String[] args) throws Exception {
        protocol();
        archiveExpiry();
        duplexOwnership();
        callLeases();
        callFailures();
        listenAndTalk();
        privacyAndFreshness();
        interruptedPlayback();
        playbackDeadlines();
        waitForSpeakerRoute();
        verifyCaptureRoute();
        System.out.println("Live audio framing, full duplex calls, legacy talk, leases and device cleanup passed.");
    }
}
