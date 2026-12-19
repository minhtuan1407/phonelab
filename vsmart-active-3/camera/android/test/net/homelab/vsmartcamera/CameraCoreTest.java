package net.homelab.vsmartcamera;

import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.nio.ByteBuffer;
import java.nio.charset.StandardCharsets;
import java.util.Arrays;

public final class CameraCoreTest {
    private static void equal(Object expected, Object actual) {
        if (!expected.equals(actual)) {
            throw new AssertionError("Expected " + expected + ", received " + actual);
        }
    }

    private static void policy() {
        CapturePolicy p = new CapturePolicy();
        equal(false, p.wanted(100));
        equal("viewers", p.mode());
        equal("unknown", p.thermal(100));
        p.battery(365, 100);
        equal("unknown", p.thermal(100));
        p.androidThermal(0, 100);
        equal("normal", p.thermal(100));
        equal(100, CapturePolicy.archivePeriod(false));
        equal(334, CapturePolicy.archivePeriod(true));
        p.renew(100);
        equal(true, p.wanted(9099));
        equal(false, p.wanted(9100));
        equal(1000, p.capturePeriod(100, PreviewResolution.STANDARD));
        equal(1000, p.detectionPeriod(100));
        p.setAlways(true);
        equal("always", p.mode());
        equal(true, p.wanted(9100));
        equal(2000, p.capturePeriod(9100, PreviewResolution.STANDARD));
        equal(2000, p.detectionPeriod(9100));
        p.setAlways(false);
        equal(false, p.wanted(9100));
        p.setAlways(false);
        equal(false, p.wanted(9101));

        p.battery(390, 1000);
        equal("warm", p.thermal(1000));
        equal(1000, p.capturePeriod(1000, PreviewResolution.STANDARD));
        equal(2000, p.detectionPeriod(1000));
        equal(0L, p.archiveAllowedUntil(1000, p.thermal(1000)));
        p.battery(420, 1001);
        equal(0L, p.archiveAllowedUntil(1001, p.thermal(1001)));
        equal("warm", p.thermal(1001));
        p.battery(380, 1001);
        equal("warm", p.thermal(1001));
        p.battery(365, 1002);
        equal("normal", p.thermal(1002));
        p.androidThermal(3, 1003);
        equal("hot", p.thermal(1003));
        p.battery(410, 1004);
        p.androidThermal(0, 1004);
        equal("hot", p.thermal(1004));
        p.battery(399, 1005);
        equal("warm", p.thermal(1005));
        p.battery(430, 1006);
        equal("hot", p.thermal(1006));
        p.battery(375, 1007);
        p.androidThermal(2, 1007);
        // The preceding hot reading was evaluated. A cool battery alone must
        // not restart capture if Android still reports moderate throttling.
        equal("hot", p.thermal(1007));
        p.androidThermal(1, 1008);
        equal("warm", p.thermal(1008));
        p.androidThermal(-1, 1009);
        equal("unknown", p.thermal(1009));
        p.battery(Integer.MIN_VALUE, 1009);
        equal(null, p.temperatureC(1009), "invalid temperature");
        p.battery(366, 1010);
        p.androidThermal(0, 1010);
        equal("unknown", p.thermal(60_000));
        p.androidThermal(0, 400_000);
        equal("unknown", p.thermal(400_000));
        equal(null, p.temperatureC(400_000), "stale battery");
    }

    private static void batterySources() {
        CapturePolicy p = new CapturePolicy();
        p.androidThermal(0, 400_000);
        p.batteryBroadcast(352, true, -1, 400_000);
        equal("unknown", p.thermal(400_000));
        p.batteryBroadcast(352, true, 10, 400_000);
        equal("unknown", p.thermal(400_000));
        p.batteryBroadcast(352, true, 401_000, 400_000);
        equal("unknown", p.thermal(400_000));
        p.gauge(365, 384, 400_000);
        p.gauge(365, 401, 400_000);
        p.gauge(Integer.MIN_VALUE, 400, 400_000);
        equal("unknown", p.thermal(400_000));
        p.gauge(365, 385, 400_000);
        equal("normal", p.thermal(400_000));
        p.batteryBroadcast(465, false, -1, 400_010);
        equal("hot", p.thermal(400_010));
        p.gauge(358, 399, 400_020);
        equal("hot", p.thermal(400_020));
        equal(46.5, p.temperatureC(400_020));
        p.batteryBroadcast(370, false, -1, 400_030);
        equal("normal", p.thermal(400_030));
        p.gauge(440, 400, 400_030);
        p.gauge(360, 399, 400_035); // An out-of-order or replayed heartbeat cannot erase a hot one.
        p.gauge(360, 400, 400_035);
        equal("hot", p.thermal(400_030));
        p.batteryBroadcast(365, true, 400_020, 400_040);
        equal(44.0, p.temperatureC(400_040));
        p.androidThermal(0, 466_000);
        equal("unknown", p.thermal(466_000));
        p.androidThermal(0, 800_000);
        equal("unknown", p.thermal(800_000));
        p.batteryBroadcast(365, true, 799_000, 800_000);
        equal("normal", p.thermal(800_000));
    }

    private static void frameRateDemand() {
        CapturePolicy p = new CapturePolicy();
        p.battery(365, 0);
        p.androidThermal(0, 0);
        p.renew(0);
        int[][] choices = {{1, 1000}, {2, 500}, {3, 334}, {5, 200}, {15, 200}, {30, 200}, {60, 200}};
        for (int[] choice : choices) {
            p.setMaxFps(choice[0], false);
            equal(choice[1], p.capturePeriod(0, PreviewResolution.STANDARD));
        }
        equal(500, p.capturePeriod(0, PreviewResolution.FULL_HD));
        equal(1000, p.capturePeriod(0, PreviewResolution.MAX));
        p.battery(395, 1);
        equal(500, p.capturePeriod(1, PreviewResolution.STANDARD));
        equal(4000, p.capturePeriod(9100, PreviewResolution.STANDARD));
        equal(false, p.videoViewing(0));
        p.renewVideo(1000);
        p.renew(9999); // The legacy JPEG path cannot keep the fast encoder open.
        equal(true, p.videoViewing(9999));
        equal(false, p.videoViewing(10000));
        equal(true, p.viewing(10000));
        p.renewVideo(10000);
        p.releaseVideo();
        equal(false, p.videoViewing(10000));
        equal(true, p.viewing(10000));
    }

    private static void nativeStreams() {
        PreviewResolution.Catalog main = new PreviewResolution.Catalog();
        PreviewResolution.Catalog auxiliary = new PreviewResolution.Catalog();
        for (PreviewResolution.Catalog camera : new PreviewResolution.Catalog[]{main, auxiliary}) {
            camera.add(1280, 720);
            camera.add(640, 480);
        }
        main.add(1920, 1080);
        PreviewResolution desired = PreviewResolution.FULL_HD;
        equal(1920, main.select(desired).width);
        equal(1280, auxiliary.select(desired).width);
        equal(PreviewResolution.HD, auxiliary.select(desired).resolution);
        equal(false, auxiliary.supports(desired));
        equal(1080, main.select(desired).height);
        equal(640, main.select(PreviewResolution.STANDARD).width);

        PreviewResolution.Catalog legacy = new PreviewResolution.Catalog();
        legacy.add(4000, 3000);  // Over the original 8 MP source limit.
        legacy.add(639, 480);    // An incomplete YUV chroma cell.
        equal(null, legacy.select(desired), "no safe input");
        legacy.add(192, 144);
        legacy.add(352, 288);
        legacy.add(1024, 768);
        equal(352, legacy.select(desired).width);
        equal(288, legacy.select(desired).height);
        equal(PreviewResolution.STANDARD, legacy.select(desired).resolution);
        equal(false, legacy.supports(PreviewResolution.HD));
    }

    private static void fullSensorAndWideStreams() {
        PreviewResolution qhd = PreviewResolution.parse("1440");
        PreviewResolution uhd = PreviewResolution.parse("2160");
        PreviewResolution max = PreviewResolution.parse("max");
        equal(true, qhd != null && uhd != null && max != null, "new picture resolution choices");
        int[][] lenses = {
                {4000, 3000, 3840, 2160},
                {3264, 2448, 3072, 1728},
                {1600, 1200, 1280, 720}
        };
        for (int[] lens : lenses) {
            PreviewResolution.Catalog streams = new PreviewResolution.Catalog(lens[0], lens[1]);
            streams.add(lens[0], lens[1]); // Native 4:3 output. The 2160 choice must stay wide.
            if (lens[0] == 4000) streams.add(4000, 3008); // Padding isn't additional sensor detail.
            streams.add(lens[2], lens[3]);
            if (lens[3] > 720) {
                streams.add(2560, 1440);
                streams.add(1920, 1080);
            }
            streams.add(4000, 2999);
            streams.add(8192, 6144);
            streams.add(Integer.MAX_VALUE - 1, 2);
            streams.add(1280, 720);
            streams.add(640, 480);
            equal(lens[0], streams.select(max).width);
            equal(lens[1], streams.select(max).height);
            equal(lens[2], streams.select(uhd).width);
            equal(lens[3], streams.select(uhd).height);
            equal(lens[3] > 1440, streams.supports(uhd));
            equal(lens[3] > 1080, streams.supports(qhd));
            equal(lens[3] == 720 ? 1280 : 2560, streams.select(qhd).width);
            equal(true, streams.supports(max));
        }
        PreviewResolution.Catalog portrait = new PreviewResolution.Catalog(3000, 4000);
        portrait.add(3008, 4000);
        portrait.add(3000, 4000);
        portrait.add(1296, 2304);
        portrait.add(1280, 720);
        equal(3000, portrait.select(max).width);
        equal(1296, portrait.select(uhd).width);
        equal(true, portrait.supports(qhd));
        equal(false, portrait.supports(uhd));
    }

    private static void hdDemand() {
        CapturePolicy p = new CapturePolicy();
        p.battery(360, 100);
        p.androidThermal(0, 100);
        PreviewResolution desired = PreviewResolution.FULL_HD;
        equal(desired, p.streamCeiling(desired, 100)); // Idle viewer sees the available ceiling.
        p.setAlways(true);
        equal(PreviewResolution.STANDARD, p.streamCeiling(desired, 100));
        p.renew(100);
        equal(desired, p.streamCeiling(desired, 100));
        equal(true, p.capturePeriod(100, PreviewResolution.HD) >= 334);
        equal(true, p.capturePeriod(100, desired) >= 500);
        equal(desired, p.streamCeiling(desired, 9099));
        equal(PreviewResolution.STANDARD, p.streamCeiling(desired, 9100));
        equal(2000, p.capturePeriod(9100, PreviewResolution.STANDARD));
        p.battery(390, 9100);
        equal(4000, p.capturePeriod(9100, PreviewResolution.STANDARD));
        p.renew(9101);
        equal(desired, p.streamCeiling(desired, 9101));
        equal(true, p.capturePeriod(9101, PreviewResolution.HD) >= 500);
        equal(true, p.capturePeriod(9101, desired) >= 1000);
    }

    private static void highResolutionDemand() {
        CapturePolicy p = new CapturePolicy();
        p.battery(365, 100);
        p.androidThermal(0, 100);
        p.setAlways(true);
        p.renew(100);
        for (String token : new String[]{"2160", "max"}) {
            PreviewResolution resolution = PreviewResolution.parse(token);
            equal(true, p.capturePeriod(100, resolution) >= 1000);
            equal(PreviewResolution.STANDARD, p.streamCeiling(resolution, 9100));
        }
        equal(true, p.capturePeriod(100, PreviewResolution.parse("1440")) >= 500);
        p.battery(395, 101);
        for (String token : new String[]{"2160", "max"}) {
            equal(true, p.capturePeriod(101, PreviewResolution.parse(token)) >= 2000);
        }
        equal(true, p.capturePeriod(101, PreviewResolution.parse("1440")) >= 1000);
        equal(true, CapturePolicy.freshFrame(1000, 3100, 2000));
        equal(false, CapturePolicy.freshFrame(1000, 5000, 2000));
        equal(false, CapturePolicy.freshFrame(1000, 2500, 200));
        equal(false, CapturePolicy.freshFrame(1000, 999, 2000));
        equal(false, CapturePolicy.freshFrame(-1, 100, 2000));
    }

    private static void recordingYieldsToLive() {
        CapturePolicy p = new CapturePolicy();
        equal(0L, p.archiveAllowedUntil(0, p.thermal(0)));
        p.androidThermal(0, 1000);
        p.battery(389, 1000);
        equal(5000L, p.archiveAllowedUntil(1000, p.thermal(1000)));
        equal(false, p.wanted(1000));

        // A warm gauge overrides a cooler broadcast. A viewer keeps the
        // standard feed and intercom, but the recorder must release both.
        p.renew(2000);
        p.gauge(390, 2, 2000);
        equal("warm", p.thermal(2000));
        equal(0L, p.archiveAllowedUntil(2000, p.thermal(2000)));
        equal(true, p.viewing(2000));
        equal(6000L, p.audioAllowedUntil(2000, p.thermal(2000)));
        p.battery(375, 3000);
        p.gauge(376, 3, 3000);
        equal(0L, p.archiveAllowedUntil(3000, p.thermal(3000)));
        p.gauge(375, 4, 4000);
        equal(8000L, p.archiveAllowedUntil(4000, p.thermal(4000)));

        p.androidThermal(1, 5000);
        equal(0L, p.archiveAllowedUntil(5000, p.thermal(5000)));
        equal(9000L, p.audioAllowedUntil(5000, p.thermal(5000)));
        p.androidThermal(0, 6000);
        equal(10000L, p.archiveAllowedUntil(6000, p.thermal(6000)));
        p.battery(430, 7000);
        equal(0L, p.archiveAllowedUntil(7000, p.thermal(7000)));
        equal(0L, p.audioAllowedUntil(7000, p.thermal(7000)));
        p.battery(400, 8000);
        equal("warm", p.thermal(8000));
        equal(0L, p.archiveAllowedUntil(8000, p.thermal(8000)));
        equal(12000L, p.audioAllowedUntil(8000, p.thermal(8000)));
        p.battery(375, 9000);
        equal(16000L, p.archiveAllowedUntil(15999, p.thermal(15999)));
        equal(0L, p.archiveAllowedUntil(16000, p.thermal(16000)));
        p.androidThermal(0, 73000);
        equal(74000L, p.archiveAllowedUntil(73000, p.thermal(73000)));
        equal(0L, p.archiveAllowedUntil(74000, p.thermal(74000)));
        equal(false, p.wanted(74000));
    }

    private static void audioThermalDeadline() {
        CapturePolicy p = new CapturePolicy();
        equal(0L, p.audioAllowedUntil(100, p.thermal(100)));
        p.battery(365, 100);
        p.androidThermal(0, 100);
        long until = p.audioAllowedUntil(100, p.thermal(100));
        equal(true, until > 100 && until <= 4100, "audio stops if the thermal handler stalls");
        equal(false, p.wanted(100));
        p.androidThermal(1, 9000);
        equal(true, p.audioAllowedUntil(9000, p.thermal(9000)) > 9000, "warm audio");
        equal(19000L, p.audioAllowedUntil(18999, p.thermal(18999)));
        equal(0L, p.audioAllowedUntil(19000, p.thermal(19000)));
        p.androidThermal(0, 65000);
        equal(65100L, p.audioAllowedUntil(65000, p.thermal(65000)));
        equal(0L, p.audioAllowedUntil(65100, p.thermal(65100)));
        p.battery(435, 65101);
        equal(0L, p.audioAllowedUntil(65101, p.thermal(65101)));
    }

    private static void sensorZoom() {
        SensorZoom main = new SensorZoom(4000, 3000, 4.0f);
        equal(4, main.maximum);
        equal(true, Arrays.equals(new int[]{0, 0, 4000, 3000}, main.crop(1)));
        equal(true, Arrays.equals(new int[]{1500, 1125, 2500, 1875}, main.crop(4)));
        SensorZoom auxiliary = new SensorZoom(1600, 1200, 2.7f);
        equal(2, auxiliary.maximum);
        equal(true, Arrays.equals(new int[]{400, 300, 1200, 900}, auxiliary.crop(4)));
        equal(1, new SensorZoom(1600, 1200, null).maximum);
        equal(1, new SensorZoom(0, 0, 4.0f).maximum);
        equal(null, new SensorZoom(0, 0, 4.0f).crop(2), "missing sensor size");
        equal(1.0, main.measured(0, 375, 4000, 2625)); // A 16:9 stream keeps the sensor's full width.
        equal(2.0, main.measured(1000, 938, 3000, 2062));
        equal(null, main.measured(0, 0, 4001, 3000), "invalid firmware crop");
        equal(null, main.measured(300, 100, 250, 400), "empty firmware crop");
    }

    private static void equal(Object expected, Object actual, String detail) {
        if (expected == null ? actual != null : !expected.equals(actual)) {
            throw new AssertionError(detail + ": received " + actual);
        }
    }

    private static void image(int rotation, int width, int height, int... values) {
        // Y contains padding and a one-byte prefix. U and V use pixel stride
        // two, with no right padding on the last row, as allowed by Camera2.
        ByteBuffer y = ByteBuffer.wrap(new byte[]{77, 0, 0, 1, 2, 3, 4, 99, 99, 0, 0, 5, 6, 7, 8});
        y.position(1);
        ByteBuffer u = ByteBuffer.wrap(new byte[]{0, 66, 21, 66, 22});
        ByteBuffer v = ByteBuffer.wrap(new byte[]{0, 66, 31, 66, 32});
        PreviewYuv preview = PreviewYuv.read(new ByteBuffer[]{y, u, v},
                new int[]{8, 6, 6}, new int[]{1, 2, 2}, 2, 0, 4, 2, rotation, PreviewResolution.STANDARD, new NightMode(), 0);
        equal(width, preview.width);
        equal(height, preview.height);
        int[] actual = new int[preview.nv21.length];
        for (int i = 0; i < actual.length; i++) actual[i] = preview.nv21[i] & 255;
        if (!Arrays.equals(values, actual)) throw new AssertionError(Arrays.toString(actual));
        equal(1, y.position());
    }

    private static void images() {
        image(0, 4, 2, 1,2,3,4, 5,6,7,8, 31,21,32,22);
        image(90, 2, 4, 5,1,6,2,7,3,8,4, 31,21,32,22);
        image(180, 4, 2, 8,7,6,5,4,3,2,1, 32,22,31,21);
        image(270, 2, 4, 4,8,3,7,2,6,1,5, 32,22,31,21);
        ByteBuffer y = ByteBuffer.allocate(1600 * 1200);
        ByteBuffer c = ByteBuffer.allocate(800 * 600);
        y.put(1197 * 1600 + 1597, (byte)101);
        PreviewYuv resized = PreviewYuv.read(new ByteBuffer[]{y, c, c},
                new int[]{1600, 800, 800}, new int[]{1, 1, 1}, 0, 0, 1600, 1200, 90, PreviewResolution.STANDARD, new NightMode(), 0);
        equal(480, resized.width);
        equal(640, resized.height);
        equal((byte)101, resized.nv21[639 * 480]);
        equal(640 * 480 * 3 / 2, resized.nv21.length);
    }

    private static void mountedImage() {
        int w = 64, h = 48;
        byte[] y = new byte[w * h], u = new byte[w * h / 4], v = new byte[u.length];
        Arrays.fill(y, (byte) 110);
        Arrays.fill(u, (byte) 90);
        Arrays.fill(v, (byte) 170);
        // Four distinct corner patches show both the direction and the entire field of view.
        for (int row = 0; row < h; row++) for (int col = 0; col < w; col++) {
            if (Math.min(col, w - 1 - col) < 4 && Math.min(row, h - 1 - row) < 4) {
                y[row * w + col] = (byte) ((row < h / 2 ? 40 : 80) + (col < w / 2 ? 0 : 20));
            }
        }
        ByteBuffer[] planes = {ByteBuffer.wrap(y), ByteBuffer.wrap(u), ByteBuffer.wrap(v)};
        int[] rows = {w, w / 2, w / 2}, pixels = {1, 1, 1};
        PreviewYuv tilted = PreviewYuv.read(planes, rows, pixels, 0, 0, w, h, 18, PreviewResolution.STANDARD, new NightMode(), 0);
        equal(76, tilted.width);
        equal(66, tilted.height);
        for (int[] sample : new int[][]{{16, 3, 40}, {73, 21, 60}, {3, 44, 80}, {59, 62, 100},
                {0, 0, 16}, {75, 65, 16}, {38, 33, 110}}) {
            equal(sample[2], tilted.nv21[sample[1] * tilted.width + sample[0]] & 255);
        }
        int uv = tilted.width * tilted.height;
        equal(128, tilted.nv21[uv] & 255);
        equal(128, tilted.nv21[uv + 1] & 255);
        int middle = uv + 16 * tilted.width + 38;
        equal(170, tilted.nv21[middle] & 255);
        equal(90, tilted.nv21[middle + 1] & 255);
        PreviewYuv portrait = PreviewYuv.read(planes, rows, pixels, 0, 0, w, h, 108, PreviewResolution.STANDARD, new NightMode(), 0);
        equal(66, portrait.width);
        equal(76, portrait.height);
        for (int[] sample : new int[][]{{62, 16, 40}, {44, 73, 60}, {21, 3, 80}, {3, 59, 100}}) {
            equal(sample[2], portrait.nv21[sample[1] * portrait.width + sample[0]] & 255);
        }
        Arrays.fill(y, (byte) 60);
        NightMode lighting = new NightMode();
        PreviewYuv.read(planes, rows, pixels, 0, 0, w, h, 45, PreviewResolution.STANDARD, lighting, 0);
        equal(false, lighting.active()); // Black padding must not darken the measured scene.

        // A full-size tilted preview must still fit the original capture budget.
        w = 640; h = 480;
        ByteBuffer luma = ByteBuffer.allocate(w * h), chroma = ByteBuffer.allocate(w * h / 4);
        for (int[] geometry : new int[][]{{18, 556, 480}, {108, 480, 556}, {198, 556, 480},
                {288, 480, 556}, {359, 634, 480}}) {
            PreviewYuv full = PreviewYuv.read(new ByteBuffer[]{luma, chroma, chroma},
                    new int[]{w, w / 2, w / 2}, pixels, 0, 0, w, h, geometry[0], PreviewResolution.STANDARD, new NightMode(), 0);
            equal(geometry[1], full.width);
            equal(geometry[2], full.height);
            equal(full.width * full.height * 3 / 2, full.nv21.length);
        }
    }

    private static void hdImages() {
        int width = 1920, height = 1080;
        ByteBuffer y = ByteBuffer.allocate(width * height);
        ByteBuffer chroma = ByteBuffer.allocate(width * height / 4);
        y.put((height - 1) * width + width - 1, (byte) 201);
        ByteBuffer[] planes = {y, chroma, chroma};
        int[] rows = {width, width / 2, width / 2}, pixels = {1, 1, 1};
        PreviewYuv portrait = PreviewYuv.read(planes, rows, pixels, 0, 0, width, height, 90,
                PreviewResolution.FULL_HD, new NightMode(), 0);
        equal(1080, portrait.width);
        equal(1920, portrait.height);
        equal((byte)201, portrait.nv21[(portrait.height - 1) * portrait.width]);
        for (PreviewResolution resolution : new PreviewResolution[]{PreviewResolution.HD, PreviewResolution.FULL_HD}) {
            PreviewYuv tilted = PreviewYuv.read(planes, rows, pixels, 0, 0, width, height, 18,
                    resolution, new NightMode(), 0);
            equal(resolution == PreviewResolution.HD ? 720 : 1080, tilted.height);
            equal(true, tilted.width > (resolution == PreviewResolution.HD ? 900 : 1300));
            equal(true, tilted.width <= resolution.longEdge);
            equal(tilted.width * tilted.height * 3 / 2, tilted.nv21.length);
        }
        PreviewYuv small = PreviewYuv.read(planes, rows, pixels, 0, 0, 320, 180, 0,
                PreviewResolution.FULL_HD, new NightMode(), 0);
        equal(320, small.width);
        equal(180, small.height);
    }

    private static void nativeImages() {
        int w = 4000, h = 3000;
        ByteBuffer y = ByteBuffer.allocateDirect(w * h);
        ByteBuffer u = ByteBuffer.allocateDirect(w * h / 2);
        ByteBuffer v = ByteBuffer.allocateDirect(w * h / 2);
        y.put(w * h - 1, (byte)201);
        u.put(w * h / 2 - 2, (byte)80);
        v.put(w * h / 2 - 2, (byte)160);
        ByteBuffer[] planes = {y, u, v};
        int[] rows = {w, w, w}, pixels = {1, 2, 2};
        PreviewResolution max = PreviewResolution.parse("max");
        NightMode day = new NightMode();
        day.select("day");
        // Each expected index is the original bottom-right sample after a clockwise rotation.
        for (int[] view : new int[][]{{0, 4000, 3000, 11999999, 17999998},
                {90, 3000, 4000, 11997000, 17997000}, {180, 4000, 3000, 0, 12000000},
                {270, 3000, 4000, 2999, 12002998}}) {
            PreviewYuv frame = PreviewYuv.read(planes, rows, pixels, 0, 0, w, h, view[0], max, day, 100);
            equal(view[1], frame.width);
            equal(view[2], frame.height);
            equal((byte)201, frame.nv21[view[3]]);
            equal((byte)160, frame.nv21[view[4]]);
            equal((byte)80, frame.nv21[view[4] + 1]);
        }
        PreviewYuv tilted = PreviewYuv.read(planes, rows, pixels, 0, 0, w, h, 319, max, day, 100);
        equal(true, tilted.width <= w && tilted.height <= h);
        equal(16, tilted.nv21[0] & 255);
        ByteBuffer longRow = ByteBuffer.allocate(4100 * 8);
        try {
            PreviewYuv.read(new ByteBuffer[]{longRow, longRow, longRow}, new int[]{4100, 2050, 2050},
                    new int[]{1, 1, 1}, 0, 0, 4100, 8, 0, max, day, 100);
            throw new AssertionError("oversized HAL input accepted");
        } catch (IllegalArgumentException expected) { }
        try {
            PreviewYuv.read(new ByteBuffer[]{longRow, longRow, longRow}, new int[]{2, 2, 2},
                    new int[]{1, 1, 1}, 0, 0, 4, 2, 0, max, day, 100);
            throw new AssertionError("overlapping input rows accepted");
        } catch (IllegalArgumentException expected) { }
    }

    private static void jpegLimit() throws Exception {
        PreviewYuv.JpegBuffer out = new PreviewYuv.JpegBuffer();
        javax.imageio.ImageIO.setUseCache(false);
        java.awt.image.BufferedImage picture = new java.awt.image.BufferedImage(13, 9, java.awt.image.BufferedImage.TYPE_INT_RGB);
        equal(true, javax.imageio.ImageIO.write(picture, "jpeg", out));
        byte[] original = out.frame();
        out.reset();
        out.write(original, 0, 2);
        // Add legal JPEG comment segments to reach the exact byte ceiling with a decodable image.
        byte[] comment = new byte[65535];
        int remaining = 8 * 1024 * 1024 - original.length;
        while (remaining > 0) {
            int size = remaining > 65535 ? 32000 : remaining;
            out.write(0xff);
            out.write(0xfe);
            out.write((size - 2) >> 8);
            out.write(size - 2);
            out.write(comment, 0, size - 4);
            remaining -= size;
        }
        out.write(original, 2, original.length - 4);
        equal(null, out.frame(), "partial JPEG");
        out.write(255);
        out.write(217);
        byte[] atLimit = out.frame();
        equal(8 * 1024 * 1024, atLimit.length);
        equal(13, javax.imageio.ImageIO.read(new ByteArrayInputStream(atLimit)).getWidth());
        out.write(0);
        equal(true, out.overflowed());
        equal(null, out.frame(), "overflow must discard the complete frame");
        out.reset(); // A lower-quality JPEG can use the same bounded output buffer after overflow.
        equal(false, out.overflowed());
        equal(true, javax.imageio.ImageIO.write(picture, "jpeg", out));
        equal(9, javax.imageio.ImageIO.read(new ByteArrayInputStream(out.frame())).getHeight());
    }

    private static int lowLight(NightMode night, int y, long at) {
        byte[] frame = {(byte)y, (byte)y, (byte)y, (byte)y, 90, (byte)155};
        night.apply(frame, 2, 2, at);
        equal((byte)90, frame[4]);
        equal((byte)155, frame[5]);
        return frame[0] & 255;
    }

    private static void lighting() {
        NightMode night = new NightMode();
        equal("auto", night.mode());
        equal(150, lowLight(night, 150, 100));
        equal(false, night.active());
        equal(48, lowLight(night, 48, 800));
        equal(false, night.active());
        equal(48, lowLight(night, 48, 1500));
        equal(true, lowLight(night, 48, 2800) > 48);
        equal(true, night.active());
        lowLight(night, 75, 3000);
        lowLight(night, 75, 10_000);
        equal(true, night.active());
        lowLight(night, 160, 11_000);
        equal(true, night.active());
        equal(160, lowLight(night, 160, 13_000));
        equal(false, night.active());

        night.select("night");
        equal(true, lowLight(night, 60, 14_000) > 60);
        equal(16, lowLight(night, 16, 15_000));
        equal(0, lowLight(night, 0, 16_000));
        night.select("day");
        equal(49, lowLight(night, 49, 17_000));
        night.select("auto");
        night.resetScene();
        equal(true, lowLight(night, 44, 18_000) > 44);
        equal(true, night.active());
        night.select("auto");
        equal(true, night.active());
        night.resetScene();
        equal(false, night.active());
        equal(160, lowLight(night, 160, 19_000));
        equal(2, NightMode.compensation(0.25f, 6));
        equal(1, NightMode.compensation(0.25f, 1));
        equal(0, NightMode.compensation(0.25f, 0));
        equal(0, NightMode.compensation(0.0f, 6));
    }

    private static void fastChoiceInLowLight() {
        CapturePolicy policy = new CapturePolicy();
        NightMode night = new NightMode();
        policy.renew(100);
        lowLight(night, 40, 110);
        equal(true, night.requiresJpeg(policy.viewing(120)));
        equal(CapturePolicy.RateChange.KEEP_JPEG, policy.setMaxFps(60, false),
                "changing rate must keep the current JPEG session and its measured lighting");
        equal(false, policy.videoViewing(120));
        equal(true, night.requiresJpeg(policy.viewing(120)));
        lowLight(night, 160, 130);
        equal(true, night.requiresJpeg(policy.viewing(130)));
        lowLight(night, 160, 2200);
        equal(false, night.requiresJpeg(policy.viewing(2200)));
        policy.renewVideo(2210);
        equal(CapturePolicy.RateChange.REOPEN, policy.setMaxFps(30, true));
        equal(false, policy.videoViewing(2210));
        night.resetScene(); // A different lens gets its own observation.
        lowLight(night, 40, 2500);
        equal(false, night.requiresJpeg(policy.viewing(12000)), "idle observation must not hold off video");
        night.select("night");
        equal(true, night.requiresJpeg(false), "forced Night applies with or without a viewer sample");
        night.select("day");
        equal(false, night.requiresJpeg(true), "Day overrides a previously dark scene");
    }

    private static void guardedFrames() {
        FrameRequest bare = FrameRequest.parse("FRAME");
        equal(true, bare.matches("0", 50));
        FrameRequest guarded = FrameRequest.parse("FRAME 2 76");
        equal(true, guarded.matches("2", 76));
        equal(false, guarded.matches("3", 76));
        equal(false, guarded.matches("2", 78)); // The viewer switched away, then back.
        equal(true, FrameRequest.parse("FRAME 3 9007199254740991").matches("3", 9_007_199_254_740_991L));
        equal(null, FrameRequest.parse("FRAME 0 9007199254740992"), "unsafe browser number");
        equal(null, FrameRequest.parse("FRAME 1 2"), "front camera");
        equal(null, FrameRequest.parse("FRAME 2 -1"), "negative generation");
        equal(null, FrameRequest.parse("FRAME 2 +1"), "signed generation");
        equal(null, FrameRequest.parse("FRAME 2 1x"), "nondecimal generation");
    }

    private static void silentOpen() {
        java.util.concurrent.Semaphore slots = new java.util.concurrent.Semaphore(2);
        OpenDelivery<String> first = OpenDelivery.reserve("first", slots, 100);
        equal(false, first.retireIfSilent(6000));
        equal(true, first.retireIfSilent(7100));
        equal(null, first.target(), "orphan has no engine or camera session");
        OpenDelivery<String> second = OpenDelivery.reserve("second", slots, 8000);
        equal(null, OpenDelivery.reserve("third", slots, 10_000), "bound unanswered opens");
        equal(null, first.arrived(), "late handle must close without touching the successor");
        equal(null, first.arrived(), "duplicate callback must not release another permit");
        equal(1, slots.availablePermits());
        equal("second", second.arrived());
        equal(false, second.retireIfSilent(20_000));
        equal(2, slots.availablePermits());
        second.detach();
        equal(null, second.arrived(), "callback after process-side shutdown");
    }

    private static byte[] exchange(CameraBroker broker, String request) throws Exception {
        ByteArrayOutputStream output = new ByteArrayOutputStream();
        broker.serve(new ByteArrayInputStream(request.getBytes(StandardCharsets.US_ASCII)), output);
        return output.toByteArray();
    }

    private static void wire() throws Exception {
        String token = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff";
        String auth = "TOKEN " + token + "\n";
        int[] accepted = {0};
        CameraBroker broker = new CameraBroker(command -> {
            accepted[0]++;
            if (command.equals("FRAME")) return new CameraBroker.Reply(200, new byte[]{-1, 0, 10});
            return CameraBroker.Reply.json(200, "{}");
        }, token);
        try {
            equal("200 2\n{}", new String(exchange(broker, auth + "STATUS\n"), StandardCharsets.US_ASCII));
            equal("200 2\n{}", new String(exchange(broker, auth + "SELECT 2\n"), StandardCharsets.US_ASCII));
            equal("200 2\n{}", new String(exchange(broker, auth + "MODE always\n"), StandardCharsets.US_ASCII));
            equal("200 2\n{}", new String(exchange(broker, auth + "NIGHT auto\n"), StandardCharsets.US_ASCII));
            equal("200 2\n{}", new String(exchange(broker, auth + "NIGHT day\n"), StandardCharsets.US_ASCII));
            equal("200 2\n{}", new String(exchange(broker, auth + "NIGHT night\n"), StandardCharsets.US_ASCII));
            equal("200 2\n{}", new String(exchange(broker, auth + "FRAME 0 0\n"), StandardCharsets.US_ASCII));
            equal("200 2\n{}", new String(exchange(broker, auth + "FRAME 3 9007199254740991\n"), StandardCharsets.US_ASCII));
            for (String setting : new String[]{"RESOLUTION 480", "RESOLUTION 720", "RESOLUTION 1080",
                    "RESOLUTION 1440", "RESOLUTION 2160", "RESOLUTION max",
                    "FPS 1", "FPS 2", "FPS 3", "FPS 5", "FPS 15", "FPS 30", "FPS 60",
                    "VIDEO 0 0", "VIDEO 9007199254740991 4294967295",
                    "ZOOM 1", "ZOOM 2", "ZOOM 3", "ZOOM 4", "LIGHT on", "LIGHT off"}) {
                equal("200 2\n{}", new String(exchange(broker, auth + setting + "\n"), StandardCharsets.US_ASCII));
            }
            for (int degrees : new int[]{0, 18, 90, 180, 270, 359}) {
                equal("200 2\n{}", new String(exchange(broker, auth + "ROTATE " + degrees + "\n"), StandardCharsets.US_ASCII));
            }
            byte[] frame = exchange(broker, auth + "FRAME\n");
            if (!Arrays.equals(frame, new byte[]{'2','0','0',' ','3','\n',-1,0,10})) throw new AssertionError();
            for (String request : new String[]{"STATUS\n", "TOKEN x\nFRAME\n", "TOKEN " + token + "0\nSTATUS\n",
                    "TOKEN " + token.substring(1) + "x\nFRAME\n"}) {
                equal(true, new String(exchange(broker, request), StandardCharsets.US_ASCII).startsWith("403 "));
            }
            for (String request : new String[]{"SELECT 1\n", "MODE unsafe\n", "NIGHT torch\n", "FRAME", "FRAME 2 9007199254740992\n", "FRAME 1 3\n", "FRAME\r\n",
                    "ROTATE 360\n", "ROTATE -1\n", "ROTATE 018\n", "ROTATE 1.5\n", "ROTATE +1\n", "ROTATE \n",
                    "RESOLUTION 0480\n", "RESOLUTION 1080p\n", "RESOLUTION 4320\n", "ZOOM 1.0\n",
                    "ZOOM +2\n", "ZOOM 04\n", "ZOOM 4 \n", "ZOOM 0\n", "ZOOM 5\n",
                    "LIGHT\n", "LIGHT toggle\n", "LIGHT on \n", "LIGHT 1\n",
                    "FPS 4\n", "FPS 01\n", "FPS 2 \n", "FPS +1\n",
                    "VIDEO\n", "VIDEO 1\n", "VIDEO 0 00\n", "VIDEO 02 0\n",
                    "VIDEO 0 -1\n", "VIDEO +0 0\n", "VIDEO 9007199254740992 1\n",
                    "VIDEO 0 4294967296\n", "VIDEO 0 1 \n", "VIDEO 0 1x\n",
                    "STATUS \n", "1234567890123456789012345678901234567890\n"}) {
                equal(true, new String(exchange(broker, auth + request), StandardCharsets.US_ASCII).startsWith("400 "));
            }
            equal(36, accepted[0]);
        } finally {
            broker.close();
        }
    }

    public static void main(String[] args) throws Exception {
        wire();
        policy();
        frameRateDemand();
        batterySources();
        images();
        mountedImage();
        nativeStreams();
        fullSensorAndWideStreams();
        hdDemand();
        highResolutionDemand();
        audioThermalDeadline();
        recordingYieldsToLive();
        sensorZoom();
        hdImages();
        nativeImages();
        jpegLimit();
        lighting();
        fastChoiceInLowLight();
        guardedFrames();
        silentOpen();
        System.out.println("Camera demand, thermal freshness, night mode, mounting angles and broker checks passed.");
    }
}
