package net.homelab.vsmartcamera;

import java.io.Closeable;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.ScheduledThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;
import java.util.function.BooleanSupplier;
import java.util.function.Consumer;
import java.util.function.LongSupplier;

/** One on-demand worker owns both devices. Broker threads only wait for bounded replies. */
final class LiveAudio implements CameraBroker.AudioEndpoint, Closeable {
    static final int RATE = 16000;
    static final int SAMPLES = CameraBroker.PCM_BYTES / 2;
    static final int SPEAKER_FRAMES = 2 * SAMPLES;
    private static final int LEASE_MS = 1500, TURN_MS = 30000, POLL_MS = 20;
    private static final int CALL_SETUP_MS = 5000, CALL_LEASE_MS = 3000;
    private static final int FRESH_MS = 500, MIC_STALL_MS = 900;
    private static final int MAX_REQUESTS = 8;

    interface Devices {
        boolean canRecord();
        Microphone openMicrophone(boolean call);
        Speaker openSpeaker();
    }
    interface Microphone {
        long routeVersion(); // Changes on Android routing and recording configuration events.
        boolean confirmed(); // Active, unsilenced and using a built-in microphone.
        int read(short[] buffer, int offset); // Nonblocking, in mono sample frames.
        void close();
    }
    interface Speaker {
        int write(short[] data, int offset); // Nonblocking, in mono sample frames.
        long playedFrames();
        default int underruns() { return 0; }
        default int primingFrames() { return SAMPLES; }
        String route();
        void finish(boolean pendingSpeech); // Ask the streaming track to play its remaining frames.
        void close();  // Immediately release any remaining audio.
    }

    private static CameraBroker.Reply error(int status, String message) {
        return CameraBroker.Reply.json(status, "{\"error\":\"" + message + "\"}");
    }
    private static final CameraBroker.Reply THERMAL = error(503, "Audio paused until the phone temperature is safe and current");
    private static final CameraBroker.Reply PERMISSION = error(503, "Phone microphone permission is unavailable");
    private static final CameraBroker.Reply DEVICE = error(503, "Phone audio device unavailable");
    private static final CameraBroker.Reply BUSY = error(503, "Phone audio is busy");
    private static final CameraBroker.Reply STOPPED = error(503, "Phone audio service stopped");
    private static final CameraBroker.Reply TALKING = error(409, "Phone microphone is paused during talkback");
    private static final CameraBroker.Reply IN_CALL = error(409, "Phone audio is in a call");
    private static final CameraBroker.Reply NO_OWNER = error(409, "This talk session is no longer active");

    private static final class Chunk {
        final long sequence, time;
        final CameraBroker.Reply reply;
        Chunk(long sequence, long time, byte[] bytes) {
            this.sequence = sequence;
            this.time = time;
            this.reply = new CameraBroker.Reply(200, bytes);
        }
    }

    private Consumer<byte[]> archive;
    private long archiveUntil;

    // Recording must never extend a live intercom caller's lease.
    void renewArchive(Consumer<byte[]> sink) {
        request(response -> {
            archive = sink;
            archiveUntil = clock.getAsLong() + LEASE_MS;
            if (speaker == null && devices.canRecord()) {
                listenUntil = archiveUntil;
                if (mic == null) openMicrophone(false);
            }
            response.complete(new CameraBroker.Reply(200, new byte[0]));
        });
    }

    private final Devices devices;
    private final BooleanSupplier safe;
    private final LongSupplier clock;
    private final ScheduledThreadPoolExecutor worker = new ScheduledThreadPoolExecutor(1,
            r -> new Thread(r, "Live phone audio"));
    private volatile boolean closed;
    private boolean tickPending;

    private final ArrayDeque<Chunk> ring = new ArrayDeque<>(3);
    private final ArrayList<CompletableFuture<CameraBroker.Reply>> listeners = new ArrayList<>();
    private Microphone mic;
    private short[] recording;
    private int recorded;
    private long sequence, lastChunkAt, listenUntil;
    private long recordingVersion = -1;

    private Speaker speaker;
    private String owner;
    private boolean call;
    private long talkUntil, turnUntil, submittedFrames, drainUntil;
    private short[] writing;
    private int written;
    private short[] routeSilence;
    private int routeFilled;
    private long silenceFrames;
    private CompletableFuture<CameraBroker.Reply> writeReply, stopReply;
    private CameraBroker.Reply stoppedInfo;
    // Keep recently closed presses past the broker deadline so a delayed START cannot reopen one.
    private final LinkedHashMap<String, Long> retired = new LinkedHashMap<>();

    LiveAudio(Devices devices, BooleanSupplier safe, LongSupplier clock) {
        this.devices = devices;
        this.safe = safe;
        this.clock = clock;
        worker.setKeepAliveTime(2, TimeUnit.SECONDS);
        worker.allowCoreThreadTimeOut(true);
        worker.setExecuteExistingDelayedTasksAfterShutdownPolicy(false);
    }

    private CameraBroker.Reply request(Consumer<CompletableFuture<CameraBroker.Reply>> operation) {
        CompletableFuture<CameraBroker.Reply> response = new CompletableFuture<>();
        synchronized (worker) {
            if (closed) return STOPPED;
            if (worker.getQueue().size() >= MAX_REQUESTS) return BUSY;
            worker.execute(() -> {
                if (response.isDone()) return;
                try {
                    CameraBroker.Reply blocked = refresh();
                    if (blocked != null) response.complete(blocked);
                    else operation.accept(response);
                } catch (RuntimeException failed) {
                    releaseAll(DEVICE);
                    response.complete(DEVICE);
                } finally {
                    scheduleTick();
                }
            });
        }
        try {
            return response.get(1250, TimeUnit.MILLISECONDS);
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
        } catch (TimeoutException | ExecutionException unavailable) {
            // A late command must not acquire a device on behalf of a client that timed out.
        } finally {
            response.cancel(false);
        }
        return DEVICE;
    }

    private CameraBroker.Reply refresh() {
        if (closed || !safe.getAsBoolean()) {
            CameraBroker.Reply reason = closed ? STOPPED : THERMAL;
            releaseAll(reason);
            return reason;
        }
        long time = clock.getAsLong();
        if (mic != null && !devices.canRecord()) releaseAll(PERMISSION);
        else if (mic != null && time >= listenUntil) releaseAll(call ? NO_OWNER : DEVICE);
        else if (speaker != null && ((!call && time >= turnUntil) || (stopReply == null && time >= talkUntil))) {
            releaseAll(NO_OWNER);
        }
        return null;
    }

    private void scheduleTick() {
        if (closed || tickPending || (mic == null && speaker == null)) return;
        tickPending = true;
        try {
            worker.schedule(this::tick, POLL_MS, TimeUnit.MILLISECONDS);
        } catch (RejectedExecutionException shutdown) {
            tickPending = false;
        }
    }

    private void tick() {
        tickPending = false;
        try {
            if (refresh() != null) return;
            if (mic != null) capture();
            if (speaker != null) {
                if (stopReply != null) {
                    if (clock.getAsLong() >= drainUntil) releaseAll(stoppedInfo);
                } else if (writing != null) {
                    write();
                }
            }
        } catch (RuntimeException failed) {
            releaseAll(DEVICE);
        } finally {
            scheduleTick();
        }
    }

    private int leaseMs() { return call ? CALL_LEASE_MS : LEASE_MS; }

    private void openMicrophone(boolean forCall) {
        mic = devices.openMicrophone(forCall);
        recording = new short[SAMPLES];
        lastChunkAt = clock.getAsLong();
    }

    @Override public CameraBroker.Reply listen(String callOwner, long cursor) {
        return request(response -> {
            if (callOwner != null) {
                if (!call || !callOwner.equals(owner)) { response.complete(NO_OWNER); return; }
            } else if (speaker != null) { response.complete(call ? IN_CALL : TALKING); return; }
            if (!devices.canRecord()) { response.complete(PERMISSION); return; }
            long time = clock.getAsLong();
            listenUntil = time + leaseMs();
            if (mic == null) openMicrophone(false);
            Chunk latest = ring.peekLast();
            if (latest != null && !currentInput(recordingVersion)) {
                discardRecording();
                latest = null;
            }
            if (cursor != 0 && latest != null && latest.sequence != cursor && time - latest.time <= FRESH_MS) {
                long next = nextSequence(cursor);
                for (Chunk chunk : ring) {
                    if (chunk.sequence == next && time - chunk.time <= FRESH_MS) {
                        response.complete(chunk.reply);
                        return;
                    }
                }
                response.complete(latest.reply); // Lagging or restarted viewer catches up to live audio.
                return;
            }
            listeners.removeIf(CompletableFuture::isDone);
            if (listeners.size() >= MAX_REQUESTS) response.complete(BUSY);
            else listeners.add(response); // Cursor zero always waits for a newly completed chunk.
        });
    }

    private static long nextSequence(long current) { return current == 0xffffffffL ? 1 : current + 1; }

    private boolean currentInput(long version) {
        return version >= 0 && version == mic.routeVersion() && mic.confirmed() && version == mic.routeVersion();
    }

    private void discardRecording() {
        recorded = 0;
        recordingVersion = -1;
        ring.clear();
    }

    private void capture() {
        long time = clock.getAsLong();
        if (time - lastChunkAt > MIC_STALL_MS) { releaseAll(DEVICE); return; }
        long version = mic.routeVersion();
        if (version != recordingVersion) {
            discardRecording();
            boolean confirmed = mic.confirmed();
            // Drain the native FIFO before collecting from a new input. Limit work per tick
            // even if Android keeps producing samples while its recording route is pending.
            for (int i = 0; i < 4; ++i) {
                int dropped = mic.read(recording, 0);
                if (dropped < 0 || dropped > SAMPLES) { releaseAll(DEVICE); return; }
                if (dropped == 0) {
                    if (confirmed && currentInput(version)) {
                        recordingVersion = version;
                        lastChunkAt = time;
                    }
                    break;
                }
            }
            return;
        }
        int count = mic.read(recording, recorded);
        if (count < 0 || count > SAMPLES - recorded) { releaseAll(DEVICE); return; }
        if (count == 0) return;
        if (!currentInput(version)) { discardRecording(); return; }
        recorded += count;
        if (recorded < SAMPLES) return;
        if (refresh() != null || mic == null) return;
        if (version != mic.routeVersion()) { discardRecording(); return; }
        sequence = nextSequence(sequence);
        byte[] bytes = new byte[4 + CameraBroker.PCM_BYTES];
        bytes[0] = (byte)(sequence >>> 24);
        bytes[1] = (byte)(sequence >>> 16);
        bytes[2] = (byte)(sequence >>> 8);
        bytes[3] = (byte)sequence;
        for (int i = 0; i < SAMPLES; ++i) {
            bytes[4 + 2*i] = (byte)recording[i];
            bytes[5 + 2*i] = (byte)(recording[i] >>> 8);
        }
        if (archive != null && time < archiveUntil) archive.accept(bytes);
        Chunk chunk = new Chunk(sequence, time, bytes);
        if (ring.size() == 3) ring.removeFirst();
        ring.addLast(chunk);
        recorded = 0;
        lastChunkAt = time;
        for (CompletableFuture<CameraBroker.Reply> listener : listeners) listener.complete(chunk.reply);
        listeners.clear();
    }

    @Override public CameraBroker.Reply talkStart(String id, boolean forCall) {
        return request(response -> {
            if (speaker != null) {
                response.complete(id.equals(owner) && forCall == call && stopReply == null ? speakerInfo(true)
                        : error(409, "Phone speaker is in use"));
                return;
            }
            long time = clock.getAsLong();
            Long ended = retired.get(id);
            if (ended != null && time - ended < 5000) { response.complete(NO_OWNER); return; }
            if (forCall && !devices.canRecord()) { response.complete(PERMISSION); return; }
            releaseAll(forCall ? IN_CALL : TALKING);
            owner = id;
            call = forCall;
            speaker = devices.openSpeaker();
            if (forCall) openMicrophone(true);
            long granted = clock.getAsLong();
            turnUntil = granted + TURN_MS;
            // A call needs both transports. After setup, requests renew only their own direction.
            talkUntil = granted + (forCall ? CALL_SETUP_MS : LEASE_MS);
            if (forCall) listenUntil = granted + CALL_SETUP_MS;
            CameraBroker.Reply blocked = refresh();
            if (blocked != null || speaker == null) {
                response.complete(blocked != null ? blocked : DEVICE);
                return;
            }
            if (!response.complete(speakerInfo(true))) releaseAll(NO_OWNER);
        });
    }

    @Override public CameraBroker.Reply talkData(String id, byte[] pcm) {
        return request(response -> {
            if (!id.equals(owner) || stopReply != null) { response.complete(NO_OWNER); return; }
            if (writing != null) { response.complete(error(409, "Previous talk chunk is still playing")); return; }
            writing = new short[pcm.length / 2];
            for (int i = 0; i < writing.length; ++i) {
                writing[i] = (short)((pcm[2*i] & 0xff) | (pcm[2*i+1] << 8));
            }
            written = 0;
            writeReply = response;
            talkUntil = clock.getAsLong() + leaseMs();
            write();
        });
    }

    private void write() {
        if (writeReply.isDone()) { releaseAll(DEVICE); return; }
        // Android may identify the active route only after the streaming track starts.
        // Never submit speech while the route is unknown. A different device fails in route().
        if (!speaker.route().equals("speaker")) {
            if (routeSilence == null) {
                int frames = Math.max(1, Math.min(SPEAKER_FRAMES, speaker.primingFrames()));
                routeSilence = new short[frames];
                routeFilled = 0;
            }
            if (routeFilled < routeSilence.length) {
                int count = speaker.write(routeSilence, routeFilled);
                if (count < 0 || count > routeSilence.length - routeFilled) { releaseAll(DEVICE); return; }
                routeFilled += count;
                silenceFrames += count;
            }
            return;
        }
        routeSilence = null;
        int count = speaker.write(writing, written);
        if (count < 0 || count > writing.length - written) { releaseAll(DEVICE); return; }
        written += count;
        submittedFrames += count;
        if (written == writing.length) {
            talkUntil = clock.getAsLong() + leaseMs();
            writeReply.complete(speakerInfo(true));
            writeReply = null;
            writing = null;
        }
    }

    private CameraBroker.Reply speakerInfo(boolean active) {
        return CameraBroker.Reply.json(200, "{\"active\":" + active + ",\"route\":\"" + speaker.route()
                + "\",\"playedFrames\":" + speaker.playedFrames() + ",\"primeFrames\":" + silenceFrames
                + ",\"underruns\":" + speaker.underruns() + "}");
    }

    @Override public CameraBroker.Reply talkStop(String id) {
        return request(response -> {
            if (!id.equals(owner) || stopReply != null) {
                if (!id.equals(owner)) retire(id); // STOP can arrive before its START, even during another turn.
                response.complete(NO_OWNER);
                return;
            }
            if (call) {
                CameraBroker.Reply info = speakerInfo(false);
                releaseAll(NO_OWNER);
                response.complete(info);
                return;
            }
            if (writeReply != null) writeReply.complete(NO_OWNER);
            writeReply = null;
            writing = null;
            long unplayed = submittedFrames == 0 ? 0 : Math.max(0, submittedFrames + silenceFrames - speaker.playedFrames());
            stoppedInfo = speakerInfo(false); // Android resets playback position on stop().
            speaker.finish(unplayed > 0);
            stopReply = response;
            if (unplayed == 0) releaseAll(stoppedInfo);
            else {
                long frames = Math.min(SPEAKER_FRAMES, unplayed);
                drainUntil = clock.getAsLong() + 40 + (frames * 1000 + RATE - 1) / RATE;
            }
        });
    }

    private void retire(String id) {
        retired.put(id, clock.getAsLong());
        if (retired.size() > 16) retired.remove(retired.keySet().iterator().next());
    }

    private void releaseAll(CameraBroker.Reply reason) {
        if (mic != null) {
            try { mic.close(); } catch (RuntimeException ignored) { }
        }
        mic = null;
        recording = null;
        discardRecording();
        if (speaker != null) {
            try { speaker.close(); } catch (RuntimeException ignored) { }
        }
        if (owner != null) retire(owner);
        owner = null;
        call = false;
        speaker = null;
        writing = null;
        submittedFrames = 0;
        routeSilence = null;
        silenceFrames = 0;
        for (CompletableFuture<CameraBroker.Reply> listener : listeners) listener.complete(reason);
        listeners.clear();
        if (writeReply != null) writeReply.complete(reason);
        if (stopReply != null) stopReply.complete(reason);
        writeReply = null;
        stopReply = null;
        stoppedInfo = null;
    }

    @Override public void close() {
        synchronized (worker) {
            if (closed) return;
            closed = true;
            worker.execute(() -> releaseAll(STOPPED));
            worker.shutdown();
        }
        try {
            worker.awaitTermination(750, TimeUnit.MILLISECONDS);
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
        }
    }
}
