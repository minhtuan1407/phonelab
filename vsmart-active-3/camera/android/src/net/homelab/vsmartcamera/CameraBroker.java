package net.homelab.vsmartcamera;

import java.io.BufferedInputStream;
import java.io.BufferedOutputStream;
import java.io.ByteArrayOutputStream;
import java.io.Closeable;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.HashSet;
import java.util.Set;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.ScheduledThreadPoolExecutor;
import java.util.concurrent.SynchronousQueue;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/** The Linux guest reaches Android loopback through QEMU's host alias. */
final class CameraBroker implements Closeable {
    interface Endpoint {
        Reply command(String command);
    }

    interface AudioEndpoint {
        Reply listen(String callOwner, long cursor);
        Reply talkStart(String owner, boolean call);
        Reply talkData(String owner, byte[] pcm);
        Reply talkStop(String owner);
    }

    static final class Reply {
        final int status;
        final byte[] body;
        Reply(int status, byte[] body) {
            this.status = status;
            this.body = body;
        }
        static Reply json(int code, String json) {
            return new Reply(code, json.getBytes(StandardCharsets.UTF_8));
        }
    }

    private static final int PORT = 18765;
    static final int PCM_BYTES = 6400;
    static final int MAX_TALK_BYTES = 2 * PCM_BYTES;
    private static final int MAX_JPEG = 8 * 1024 * 1024;
    static final int MAX_VIDEO = 2 * 1024 * 1024;
    private static final int MAX_JSON = 32 * 1024;
    private static final Pattern LISTEN = Pattern.compile("(?:LISTEN|CALLLISTEN ([0-9a-f]{16})) ([0-9]{1,10})");
    private static final Pattern TALK_CONTROL = Pattern.compile("(TALKSTART|CALLSTART|TALKSTOP) ([0-9a-f]{16})");
    private static final Pattern TALK_DATA = Pattern.compile("TALKDATA ([0-9a-f]{16}) ([1-9][0-9]{0,4})");
    private final Endpoint endpoint;
    private final AudioEndpoint audio;
    private final byte[] authLine;
    private final ThreadPoolExecutor clients = new ThreadPoolExecutor(4, 4, 30, TimeUnit.SECONDS,
            new SynchronousQueue<>(), runnable -> new Thread(runnable, "Camera bridge request"));
    private final ScheduledThreadPoolExecutor deadlines = new ScheduledThreadPoolExecutor(1,
            runnable -> new Thread(runnable, "Camera bridge timeouts"));
    private final Set<Socket> active = new HashSet<>();
    private ServerSocket listener;
    private boolean closed;

    CameraBroker(Endpoint endpoint, String token) {
        this(endpoint, null, token);
    }

    CameraBroker(Endpoint endpoint, AudioEndpoint audio, String token) {
        if (token == null || !token.matches("[0-9a-f]{64}")) {
            throw new IllegalArgumentException("Invalid camera bridge credential");
        }
        this.endpoint = endpoint;
        this.audio = audio;
        authLine = ("TOKEN " + token).getBytes(StandardCharsets.US_ASCII);
        clients.allowCoreThreadTimeOut(true);
        deadlines.setRemoveOnCancelPolicy(true);
    }

    synchronized void start() throws IOException {
        if (closed) throw new IOException("Camera bridge is closed");
        if (listener != null) return;
        ServerSocket server = new ServerSocket();
        try {
            server.setReuseAddress(true);
            InetAddress loopback = InetAddress.getByAddress(new byte[]{127, 0, 0, 1});
            server.bind(new InetSocketAddress(loopback, PORT), 8);
        } catch (IOException | RuntimeException e) {
            quietlyClose(server);
            throw e;
        }
        listener = server;
        new Thread(() -> accept(server), "Camera bridge listener").start();
    }

    private void accept(ServerSocket server) {
        while (!server.isClosed()) {
            try {
                dispatch(server.accept());
            } catch (IOException e) {
                if (server.isClosed()) return;
                try {
                    Thread.sleep(250);
                } catch (InterruptedException interrupted) {
                    Thread.currentThread().interrupt();
                    return;
                }
            }
        }
    }

    private synchronized void dispatch(Socket socket) {
        if (closed) {
            quietlyClose(socket);
            return;
        }
        active.add(socket);
        try {
            clients.execute(() -> {
                try (Socket client = socket) {
                    // A wall-clock deadline also bounds slow trickle reads and blocked writes.
                    ScheduledFuture<?> timeout = deadlines.schedule(() -> quietlyClose(client), 4, TimeUnit.SECONDS);
                    try {
                        client.setSoTimeout(2000);
                        // Send the short header and talk acknowledgement in one TCP write.
                        serve(new BufferedInputStream(client.getInputStream(), 128),
                                new BufferedOutputStream(client.getOutputStream(), 512));
                    } finally {
                        timeout.cancel(false);
                    }
                } catch (IOException | RejectedExecutionException ignored) {
                    // Disconnects and service shutdown are normal.
                } finally {
                    synchronized (CameraBroker.this) {
                        active.remove(socket);
                    }
                }
            });
        } catch (RejectedExecutionException full) {
            active.remove(socket);
            quietlyClose(socket);
        }
    }

    private static byte[] line(InputStream input, int limit) throws IOException {
        ByteArrayOutputStream bytes = new ByteArrayOutputStream(limit);
        for (;;) {
            int next = input.read();
            if (next == '\n') return bytes.toByteArray();
            if (next < 32 || next > 126 || bytes.size() == limit) return null;
            bytes.write(next);
        }
    }

    static int mountRotation(String command) {
        if (!command.startsWith("ROTATE ") || command.length() < 8 || command.length() > 10 ||
                (command.length() > 8 && command.charAt(7) == '0')) return -1;
        int degrees = 0;
        for (int i = 7; i < command.length(); i++) {
            int digit = command.charAt(i) - '0';
            if (digit < 0 || digit > 9) return -1;
            degrees = degrees * 10 + digit;
        }
        return degrees < 360 ? degrees : -1;
    }

    private static Reply invalid() { return Reply.json(400, "{\"error\":\"Invalid command\"}"); }

    private Reply audioCommand(String command, InputStream input) throws IOException {
        Matcher listen = LISTEN.matcher(command);
        if (listen.matches()) {
            long cursor = Long.parseLong(listen.group(2));
            return cursor <= 0xffffffffL ? audio.listen(listen.group(1), cursor) : invalid();
        }
        Matcher control = TALK_CONTROL.matcher(command);
        if (control.matches()) {
            String action = control.group(1), owner = control.group(2);
            return action.equals("TALKSTOP") ? audio.talkStop(owner) : audio.talkStart(owner, action.equals("CALLSTART"));
        }
        Matcher data = TALK_DATA.matcher(command);
        if (!data.matches()) return invalid();
        int length = Integer.parseInt(data.group(2));
        if (length < 2 || length > MAX_TALK_BYTES || (length & 1) != 0) return invalid();
        byte[] pcm = new byte[length];
        int offset = 0;
        while (offset < length) {
            int count = input.read(pcm, offset, length - offset);
            if (count <= 0) return invalid();
            offset += count;
        }
        return audio.talkData(data.group(1), pcm);
    }

    void serve(InputStream input, OutputStream output) throws IOException {
        byte[] supplied = line(input, authLine.length);
        Reply reply;
        boolean frame = false, video = false, listen = false, talk = false, archive = false;
        if (supplied == null || !MessageDigest.isEqual(authLine, supplied)) {
            reply = Reply.json(403, "{\"error\":\"Access denied\"}");
        } else {
            byte[] request = line(input, 64);
            String command = request == null ? "" : new String(request, StandardCharsets.US_ASCII);
            archive = command.equals("HISTORY");
            frame = FrameRequest.parse(command) != null;
            video = VideoRequest.parse(command) != null;
            listen = command.startsWith("LISTEN ") || command.startsWith("CALLLISTEN ");
            talk = command.startsWith("TALK") || command.startsWith("CALLSTART ");
            switch (command) {
                case "HISTORY":
                case "STATUS":
                case "SELECT 0":
                case "SELECT 2":
                case "SELECT 3":
                case "MODE always":
                case "MODE viewers":
                case "NIGHT auto":
                case "NIGHT day":
                case "NIGHT night":
                case "LIGHT on":
                case "LIGHT off":
                case "RESOLUTION 480":
                case "RESOLUTION 720":
                case "RESOLUTION 1080":
                case "RESOLUTION 1440":
                case "RESOLUTION 2160":
                case "RESOLUTION max":
                case "ZOOM 1":
                case "ZOOM 2":
                case "ZOOM 3":
                case "ZOOM 4":
                case "FPS 1":
                case "FPS 2":
                case "FPS 3":
                case "FPS 5":
                case "FPS 15":
                case "FPS 30":
                case "FPS 60":
                    reply = endpoint.command(command);
                    break;
                default:
                    if (frame || video || mountRotation(command) >= 0) reply = endpoint.command(command);
                    else if ((listen || talk) && audio != null) reply = audioCommand(command, input);
                    else reply = invalid();
            }
        }
        if (listen && reply.status == 200) {
            if (reply.body.length != 4 + PCM_BYTES ||
                    (reply.body[0] | reply.body[1] | reply.body[2] | reply.body[3]) == 0) {
                reply = Reply.json(503, "{\"error\":\"Live audio unavailable\"}");
            }
        } else {
            int limit = frame && reply.status == 200 ? MAX_JPEG : (listen || talk ? 1024 : MAX_JSON);
            if ((video || archive) && reply.status == 200) limit = MAX_VIDEO;
            if (reply.body.length > limit) reply = Reply.json(503, "{\"error\":\"Camera response too large\"}");
        }
        output.write((reply.status + " " + reply.body.length + "\n").getBytes(StandardCharsets.US_ASCII));
        output.write(reply.body);
        output.flush();
    }

    private static void quietlyClose(Closeable object) {
        try { object.close(); } catch (IOException ignored) { }
    }

    @Override public synchronized void close() {
        if (closed) return;
        closed = true;
        if (listener != null) quietlyClose(listener);
        for (Socket client : active) quietlyClose(client);
        clients.shutdownNow();
        deadlines.shutdownNow();
    }
}
