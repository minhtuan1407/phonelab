package net.homelab.vsmartcamera;

/** One volatile torch turn. Only the camera handler changes it. Times are elapsed realtime. */
final class CameraLight {
    private enum Phase { OFF, STARTING, ON, STOPPING }
    private static final int TURN_MS = 60_000;
    private static final int CONFIRM_MS = 3000;
    private Phase phase = Phase.OFF;
    private long revision;
    private long endsAt;
    private long confirmBy;
    private String blocked = "camera";
    private boolean unconfirmed;

    long revision() { return revision; }
    boolean wanted() { return phase == Phase.STARTING || phase == Phase.ON; }
    boolean stopping() { return phase == Phase.STOPPING; }
    long offFrameRevision(boolean torch) { return stopping() && !torch ? revision : -1; }
    String reason() { return blocked != null ? blocked : unconfirmed ? "unconfirmed" : null; }
    String state() {
        switch (phase) {
            case STARTING: return "starting";
            case ON: return "on";
            case STOPPING: return "stopping";
            default: return reason() == null ? "off" : "unavailable";
        }
    }

    int seconds(long now) { return wanted() ? (int) Math.max(0, (endsAt - now + 999) / 1000) : 0; }

    void check(long now, boolean hasFlash, boolean viewing, String thermal, boolean ready, boolean hasSurface) {
        if (!hasFlash) blocked = "lens";
        else if (!viewing) blocked = "viewer";
        else if (!"normal".equals(thermal) && !"warm".equals(thermal)) blocked = "thermal";
        else if (!ready) blocked = "camera";
        else if (!hasSurface) blocked = "stream";
        else blocked = null;
        if (blocked != null) stop(now);
        expire(now);
    }

    void set(boolean on, long now) {
        expire(now);
        if (!on) {
            unconfirmed = false;
            stop(now);
        } else if (phase == Phase.OFF && blocked == null) {
            unconfirmed = false;
            phase = Phase.STARTING;
            revision++;
            endsAt = now + TURN_MS;
            confirmBy = now + CONFIRM_MS;
        }
    }

    void stop(long now) {
        if (!wanted()) return;
        phase = Phase.STOPPING;
        revision++;
        confirmBy = now + CONFIRM_MS;
    }

    void failed(long now) {
        if (!wanted()) return;
        unconfirmed = true;
        stop(now);
    }

    private void expire(long now) {
        if (!wanted()) return;
        if (now >= endsAt) stop(now);
        else if (now >= confirmBy) failed(now);
    }

    long deadline() {
        if (wanted()) return Math.min(endsAt, confirmBy);
        return phase == Phase.STOPPING ? confirmBy : Long.MAX_VALUE;
    }

    void result(long version, boolean applied, long now) {
        expire(now);
        if (version != revision) return;
        if (wanted()) {
            phase = applied ? Phase.ON : Phase.STARTING;
            if (applied) confirmBy = now + CONFIRM_MS;
        } else if (phase == Phase.STOPPING && applied) {
            closed();
        }
    }

    boolean needsClose(long now) { return phase == Phase.STOPPING && now >= confirmBy; }

    void closed() {
        if (phase != Phase.OFF) revision++;
        phase = Phase.OFF;
    }

    static boolean preferSurface(int width, int height, int currentPixels) {
        return width > 0 && width <= 640 && height > 0 && height <= 480 && width * height < currentPixels;
    }
}
