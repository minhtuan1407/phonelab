package net.homelab.vsmartcamera;

public final class CameraLightTest {
    private static void check(boolean matches, String message) {
        if (!matches) throw new AssertionError(message);
    }

    private static CameraLight ready(long now) {
        CameraLight light = new CameraLight();
        light.check(now, true, true, "normal", true, true);
        return light;
    }

    private static void boundedTurn() {
        CameraLight light = ready(1000);
        light.set(true, 1000);
        long on = light.revision();
        check("starting".equals(light.state()) && light.seconds(1000) == 60, "on needs hardware confirmation");
        light.result(on, false, 1010);
        check("starting".equals(light.state()), "requested torch is not evidence of light");
        for (long now = 1100; now <= 60_999; now += 1000) {
            light.set(true, now);
            light.result(on, true, now);
            check(light.revision() == on && "on".equals(light.state()), "duplicate on must be idempotent");
        }
        check(light.seconds(60_999) == 1, "retries must not extend the 60 second turn");
        light.result(on, true, 61_000);
        check(!light.wanted() && "stopping".equals(light.state()) && light.seconds(61_000) == 0,
                "a delayed callback at the deadline must turn the torch off");
        long off = light.revision();
        light.set(false, 61_010);
        light.set(true, 61_011);
        light.result(on, true, 61_012);
        check(light.revision() == off && "stopping".equals(light.state()), "wait for this off request");
        light.result(off, true, 61_020);
        check("off".equals(light.state()), "confirmed off");
        light.set(true, 61_030);
        light.result(off, true, 61_031);
        check("starting".equals(light.state()), "obsolete off result cannot confirm the new on request");
    }

    private static void unconfirmed() {
        CameraLight light = ready(1000);
        light.set(true, 1000);
        long first = light.revision();
        light.result(first, false, 1800);
        light.check(4100, true, true, "normal", true, true);
        check(!light.wanted() && "unconfirmed".equals(light.reason()), "missing flash metadata must stop the torch");
        light.result(first, true, 4200);
        check("stopping".equals(light.state()), "a late on cannot release the torch");
        light.result(light.revision(), false, 4300);
        check(light.needsClose(7200), "unconfirmed off must close the camera");
        light.closed();
        check("unavailable".equals(light.state()) && !light.needsClose(7300), "closed device releases the light");
        light.set(true, 7500);
        light.result(light.revision(), true, 7600);
        light.result(light.revision(), false, 7700);
        check(!"on".equals(light.state()), "loss of reported flash must clear confirmed on");
        light.check(10_601, true, true, "normal", true, true);
        check(!light.wanted(), "unconfirmed continued torch is bounded");
    }

    private static void pacedFrameAfterOff() {
        CameraLight light = ready(1000);
        long beforeTurn = light.offFrameRevision(false);
        light.set(true, 1010);
        long litFrame = light.offFrameRevision(true);
        light.result(light.revision(), true, 1020);
        light.set(false, 1030);
        light.result(light.revision(), false, 1040); // The first private OFF exposure still contains flash.
        light.result(beforeTurn, true, 1050);
        light.result(litFrame, true, 1060);
        light.result(light.offFrameRevision(true), true, 1065);
        check("stopping".equals(light.state()), "earlier frames and frames requesting TORCH cannot prove off");
        long offFrame = light.offFrameRevision(false);
        light.result(offFrame, true, 3020); // The next ordinary warm, native-resolution frame reports OFF.
        check("off".equals(light.state()) && !light.needsClose(4031), "paced OFF result keeps the camera open");
        light.set(true, 3030);
        light.result(offFrame, true, 3040);
        check("starting".equals(light.state()), "a late paced result cannot confirm a subsequent turn");
    }

    private static void guard(long now, boolean flash, boolean viewer, String thermal, boolean camera,
                              boolean stream, String reason) {
        CameraLight light = ready(100);
        light.set(true, 100);
        long on = light.revision();
        light.result(on, true, 110);
        light.check(now, flash, viewer, thermal, camera, stream);
        check(!light.wanted() && reason.equals(light.reason()), "safety guard " + reason);
        light.result(on, true, now + 1);
        light.result(light.revision(), true, now + 2);
        light.set(true, now + 3);
        light.set(false, now + 4);
        check(!light.wanted() && "unavailable".equals(light.state()), "unavailable guard " + reason);
        light.check(now + 10, true, true, "normal", true, true);
        check("off".equals(light.state()), "restoring conditions must never relight: " + reason);
    }

    private static void viewersAndRate() {
        CapturePolicy policy = new CapturePolicy();
        policy.battery(396, 1000);
        policy.androidThermal(0, 1000);
        policy.setAlways(true);
        policy.renew(1000);
        CameraLight light = ready(1000);
        light.set(true, 1000);
        for (long now = 1000; now <= 10_000; now += 100) {
            light.check(now, true, policy.viewing(now), policy.thermal(now), true, true);
            if (now < 10_000) {
                light.result(light.revision(), true, now);
                check("on".equals(light.state()), "live viewer and fresh warm readings");
                check(policy.capturePeriod(now, PreviewResolution.MAX) == 2000, "warm native frames remain paced");
                check(policy.detectionPeriod(now) == 2000, "detector keeps the warm cadence");
            }
        }
        check(policy.wanted(10_000) && !light.wanted(), "continuous detection must not retain the lamp");
        check("viewer".equals(light.reason()), "ordinary light and status reads never renew the viewer lease");
        light.closed();
        policy.renew(10_001);
        light.check(10_001, true, policy.viewing(10_001), policy.thermal(10_001), true, true);
        check("off".equals(light.state()), "a returning viewer must request a new turn");
    }

    private static void smallSurface() {
        int smallest = Integer.MAX_VALUE;
        for (int[] size : new int[][]{{4000, 3000}, {640, 480}, {320, 240}, {160, 120}, {1920, 1080}, {0, 2}}) {
            if (CameraLight.preferSurface(size[0], size[1], smallest)) smallest = size[0] * size[1];
        }
        check(smallest == 160 * 120, "choose the smallest supported light-only output");
        check(!CameraLight.preferSurface(1920, 1080, Integer.MAX_VALUE), "never repeat a full HD or native stream");
    }

    public static void main(String[] args) {
        boundedTurn();
        unconfirmed();
        pacedFrameAfterOff();
        guard(200, false, true, "normal", true, true, "lens");
        guard(200, true, false, "normal", true, true, "viewer");
        guard(200, true, true, "hot", true, true, "thermal");
        guard(200, true, true, "unknown", true, true, "thermal");
        guard(200, true, true, "normal", false, true, "camera");
        guard(200, true, true, "normal", true, false, "stream");
        viewersAndRate();
        smallSurface();
        System.out.println("Camera light lease, hardware confirmations, fail-safe shutdown and capture-rate checks passed.");
    }
}
