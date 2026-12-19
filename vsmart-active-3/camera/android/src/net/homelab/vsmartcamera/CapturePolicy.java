package net.homelab.vsmartcamera;

/** Times are elapsed-realtime milliseconds. All state belongs to the camera handler. */
final class CapturePolicy {
    static final int VIEWER_LEASE_MS = 9000;
    static final int ANDROID_SAMPLE_MS = 2000;
    private static final int MAX_ANDROID_AGE_MS = 10_000;
    private static final int MAX_BATTERY_AGE_MS = 65_000;

    private long lastViewer = -1;
    private long lastVideoViewer = -1;
    private int maxFps = 1;
    private long lastBattery = -1;
    private long lastAndroid = -1;
    private long lastGauge = -1;
    private int gaugeTenths;
    private int tenthsC;
    private int androidLevel;
    private boolean always;
    private boolean warm;
    private boolean hot;

    private static boolean fresh(long sample, long now, int age) {
        return sample >= 0 && now >= sample && now - sample < age;
    }

    void renew(long now) { lastViewer = now; }
    void renewVideo(long now) { lastVideoViewer = now; renew(now); }
    void releaseVideo() { lastVideoViewer = -1; }
    boolean videoViewing(long now) { return fresh(lastVideoViewer, now, VIEWER_LEASE_MS); }
    int maxFps() { return maxFps; }
    enum RateChange { PACING_ONLY, KEEP_JPEG, REOPEN }
    RateChange setMaxFps(int rate, boolean encoding) {
        if (rate == maxFps) return RateChange.PACING_ONLY;
        boolean changesVideo = rate > 5 || maxFps > 5;
        maxFps = rate;
        if (!changesVideo) return RateChange.PACING_ONLY;
        releaseVideo();
        return encoding ? RateChange.REOPEN : RateChange.KEEP_JPEG;
    }
    void setAlways(boolean enabled) { always = enabled; }
    String mode() { return always ? "always" : "viewers"; }

    boolean viewing(long now) { return fresh(lastViewer, now, VIEWER_LEASE_MS); }
    boolean wanted(long now) { return always || viewing(now); }

    PreviewResolution streamCeiling(PreviewResolution desired, long now) {
        return always && !viewing(now) ? PreviewResolution.STANDARD : desired;
    }

    void batteryBroadcast(int reading, boolean initialSticky, long eventAt, long receivedAt) {
        // Android 10's ordinary sticky broadcast may have no measurement timestamp.
        // A repeated read of that cached intent must never certify the battery as cool.
        if (eventAt >= 0) {
            if (fresh(eventAt, receivedAt, MAX_BATTERY_AGE_MS) && eventAt >= lastBattery) battery(reading, eventAt);
        } else if (!initialSticky) {
            battery(reading, receivedAt);
        }
    }

    private static boolean validTemperature(int reading) { return reading >= -200 && reading <= 850; }

    void battery(int reading, long now) {
        if (!validTemperature(reading)) {
            lastBattery = -1;
            return;
        }
        tenthsC = reading;
        lastBattery = now;
        latchHeat(reading);
    }

    void gauge(int reading, long elapsedSeconds, long receivedAt) {
        if (!validTemperature(reading) || elapsedSeconds < 0 || elapsedSeconds > receivedAt / 1000) return;
        long measuredAt = elapsedSeconds * 1000;
        if (receivedAt - measuredAt > 15_000 || measuredAt <= lastGauge) return;
        gaugeTenths = reading;
        lastGauge = measuredAt;
        latchHeat(reading);
    }

    private void latchHeat(int reading) {
        if (reading >= 430) hot = true;
        if (reading >= 390) warm = true;
    }

    void androidThermal(int level, long now) {
        if (level < 0 || level > 6) {
            lastAndroid = -1;
            return;
        }
        androidLevel = level;
        lastAndroid = now;
        if (level >= 3) hot = true;
        if (level >= 1) warm = true;
    }

    private int currentTemperature(long now) {
        int broadcast = fresh(lastBattery, now, MAX_BATTERY_AGE_MS) ? tenthsC : Integer.MIN_VALUE;
        int gauge = fresh(lastGauge, now, MAX_BATTERY_AGE_MS) ? gaugeTenths : Integer.MIN_VALUE;
        return Math.max(broadcast, gauge);
    }

    Double temperatureC(long now) {
        int temperature = currentTemperature(now);
        return temperature == Integer.MIN_VALUE ? null : temperature / 10.0;
    }

    String thermal(long now) {
        int temperature = currentTemperature(now);
        boolean androidKnown = fresh(lastAndroid, now, MAX_ANDROID_AGE_MS);
        if (temperature >= 430 || (androidKnown && androidLevel >= 3)) return "hot";
        if (temperature == Integer.MIN_VALUE || !androidKnown) return "unknown";
        if (hot && temperature <= 400 && androidLevel <= 1) hot = false;
        if (hot) return "hot";
        if (temperature <= 375 && androidLevel == 0) warm = false;
        return warm ? "warm" : "normal";
    }

    // Background video and room audio yield at the warm warning. Reuse
    // thermal()'s recovery threshold and the same sensor freshness deadlines
    // as live audio, without taking a viewer lease.
    long archiveAllowedUntil(long now, String thermal) {
        return "normal".equals(thermal) ? audioAllowedUntil(now, thermal) : 0;
    }

    static int archivePeriod(boolean night) {
        return night ? 334 : 100;
    }

    long audioAllowedUntil(long now, String thermal) {
        if (!thermal.equals("normal") && !thermal.equals("warm")) return 0;
        long sourceDeadline = Math.min(lastAndroid + MAX_ANDROID_AGE_MS,
                Math.max(lastBattery, lastGauge) + MAX_BATTERY_AGE_MS);
        return Math.min(sourceDeadline, now + 2 * ANDROID_SAMPLE_MS);
    }

    static boolean freshFrame(long taken, long now, int period) {
        return fresh(taken, now, Math.max(1500, 2 * period));
    }

    int capturePeriod(long now, PreviewResolution resolution) {
        return Math.max((1000 + maxFps - 1) / maxFps, jpegPeriod(now, resolution));
    }

    private int jpegPeriod(long now, PreviewResolution resolution) {
        boolean throttled = thermal(now).equals("warm");
        if (!viewing(now)) return throttled ? 4000 : 2000;
        if (resolution == PreviewResolution.UHD || resolution == PreviewResolution.MAX) return throttled ? 2000 : 1000;
        if (resolution == PreviewResolution.QHD) return throttled ? 1500 : 750;
        if (resolution == PreviewResolution.FULL_HD) return throttled ? 1000 : 500;
        if (resolution == PreviewResolution.HD) return throttled ? 500 : 334;
        return throttled ? 500 : 200;
    }

    int detectionPeriod(long now) {
        if (!viewing(now)) return capturePeriod(now, PreviewResolution.STANDARD);
        return thermal(now).equals("warm") ? 2000 : 1000;
    }
}
