package net.homelab.vsmartcamera;

import android.Manifest;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.pm.PackageManager;
import android.graphics.ImageFormat;
import android.graphics.Rect;
import android.graphics.YuvImage;
import android.hardware.HardwareBuffer;
import android.hardware.camera2.CameraAccessException;
import android.hardware.camera2.CameraCaptureSession;
import android.hardware.camera2.CameraCharacteristics;
import android.hardware.camera2.CameraConstrainedHighSpeedCaptureSession;
import android.hardware.camera2.CameraDevice;
import android.hardware.camera2.CameraManager;
import android.hardware.camera2.CaptureFailure;
import android.hardware.camera2.CaptureRequest;
import android.hardware.camera2.CaptureResult;
import android.hardware.camera2.TotalCaptureResult;
import android.hardware.camera2.params.StreamConfigurationMap;
import android.media.Image;
import android.media.ImageReader;
import android.os.BatteryManager;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.PowerManager;
import android.os.SystemClock;
import android.util.Log;
import android.util.Range;
import android.util.Rational;
import android.util.Size;
import android.view.Surface;
import android.view.WindowManager;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.nio.ByteBuffer;
import java.io.IOException;
import java.security.SecureRandom;
import java.util.Arrays;
import java.util.Collections;
import java.util.HashMap;
import java.util.Map;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.Executor;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.Semaphore;
import java.util.concurrent.SynchronousQueue;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.function.Consumer;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.FutureTask;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;
import java.util.concurrent.atomic.AtomicBoolean;

/** The handler owns the camera, viewer lease, thermal policy, and volatile results. */
final class CameraEngine implements CameraBroker.Endpoint {
    private static final String TAG = "VsmartCamera";
    private static final String[] IDS = {"0", "2", "3"};
    private static final String[] NAMES = {"Main", "Auxiliary (2 MP)", "Ultrawide"};
    private static final int HAL_TIMEOUT_MS = 5000;
    // One normal open and one recovery attempt. Lost callbacks cannot create unbounded HAL requests.
    private static final Semaphore OPEN_SLOTS = new Semaphore(2);
    private static final String TEMPERATURE = "net.homelab.vsmartcamera.TEMPERATURE";
    private final Context app;
    private final CameraManager cameras;
    private final PowerManager power;
    private final WindowManager window;
    private final HandlerThread thread = new HandlerThread("Rear cameras");
    private final Handler handler;
    private final ThreadPoolExecutor opener = new ThreadPoolExecutor(0, 1, 15, TimeUnit.SECONDS,
            new SynchronousQueue<>(), r -> new Thread(r, "Rear camera open"));
    private final ExecutorService inference = Executors.newSingleThreadExecutor(r -> new Thread(r, "Person inference"));
    final ArchiveEncoder archive = new ArchiveEncoder(this::archiveAllowed);
    private final CapturePolicy policy = new CapturePolicy();
    private final CameraLight light = new CameraLight();
    private final NightMode night = new NightMode();
    private final Map<Integer, String> videoEncoders = new HashMap<>();
    private final Lens[] lenses = new Lens[IDS.length];
    private final Map<String, Long> lastLog = new HashMap<>();
    private final Runnable tick = this::drive;
    private final PowerManager.OnThermalStatusChangedListener thermalListener = level -> {
        policy.androidThermal(level, now());
        // A queued notification can precede a newer poll on this handler.
        lastPowerPoll = -1;
        drive();
    };
    private final BroadcastReceiver batteryReceiver = new BroadcastReceiver() {
        @Override public void onReceive(Context context, Intent intent) {
            if (!Intent.ACTION_BATTERY_CHANGED.equals(intent.getAction())) return;
            int value = intent.getBooleanExtra(BatteryManager.EXTRA_PRESENT, true)
                    ? intent.getIntExtra(BatteryManager.EXTRA_TEMPERATURE, Integer.MIN_VALUE) : Integer.MIN_VALUE;
            long stamp = intent.getLongExtra("android.os.extra.EVENT_TIMESTAMP", -1);
            policy.batteryBroadcast(value, isInitialStickyBroadcast(), stamp, now());
            drive();
        }
    };

    private final BroadcastReceiver gaugeReceiver = new BroadcastReceiver() {
        @Override public void onReceive(Context context, Intent intent) {
            if (!TEMPERATURE.equals(intent.getAction()) || !app.getPackageName().equals(intent.getPackage())) return;
            policy.gauge(intent.getIntExtra("deciC", Integer.MIN_VALUE),
                    intent.getLongExtra("elapsedSeconds", -1), now());
            drive();
        }
    };

    private int selected;
    private Capture active;
    private String state = "idle";
    private String message;
    private String lastThermal;
    private String cameraProblem;
    private long nextRetry;
    private int retryDelay = 2000;
    private long lastCatalog = -1;
    private long lastPowerPoll = -1;
    private PowerManager.WakeLock captureWake;
    private long wakeRenewed = -1;
    private boolean batteryRegistered;
    private boolean gaugeRegistered;
    private boolean thermalRegistered;
    private volatile boolean closing;
    private volatile long thermalAllowedUntil;
    private volatile long archiveAllowedUntil;

    // A fresh service instance must also invalidate browser state from before its restart.
    private volatile long generation = new SecureRandom().nextLong() & FrameRequest.MAX_GENERATION;
    private final AtomicBoolean releaseQueued = new AtomicBoolean();
    private long sampleAt = -1;
    private long jpegAt = -1;
    private byte[] jpeg;
    private PreviewYuv.JpegBuffer encoder;
    private double fps;
    private int mountRotation;
    private PreviewResolution resolution = PreviewResolution.STANDARD;
    private int zoom = 1;
    private Double appliedZoom;
    private int frameRotation = -1;
    private int previewWidth, previewHeight;
    private boolean detecting;
    private long detectionStarted = -1;
    private long detectionAt = -1;
    private long detectorRetry;
    private boolean viewerNightSample;
    private long videoRetryAt;
    private JSONArray boxes;
    // Only the inference worker constructs, runs, and closes the detector.
    private PersonDetector detector;

    CameraEngine(Context context) {
        app = context.getApplicationContext();
        cameras = app.getSystemService(CameraManager.class);
        power = app.getSystemService(PowerManager.class);
        window = app.getSystemService(WindowManager.class);
        thread.start();
        handler = new Handler(thread.getLooper());
        handler.post(this::initialize);
    }

    private static long now() { return SystemClock.elapsedRealtime(); }

    /** The audio worker can check this without a handler round trip or renewing a viewer lease. */
    boolean audioAllowed() { return !closing && now() < thermalAllowedUntil; }
    private boolean archiveAllowed() { return !closing && now() < archiveAllowedUntil; }

    private void initialize() {
        if (closing) return;
        try {
            for (int rate : new int[]{15, 30, 60}) {
                String encoder = CameraVideo.encoderFor(rate);
                if (encoder != null) videoEncoders.put(rate, encoder);
            }
        } catch (RuntimeException e) {
            diagnostic("video-codec", "Hardware video encoder unavailable", true);
        }
        scan();
        try {
            app.registerReceiver(batteryReceiver, new IntentFilter(Intent.ACTION_BATTERY_CHANGED), null, handler);
            batteryRegistered = true;
        } catch (RuntimeException e) {
            diagnostic("battery", "Battery temperature source unavailable", true);
        }
        try {
            // The sender must hold DUMP. The application itself never requests this permission.
            app.registerReceiver(gaugeReceiver, new IntentFilter(TEMPERATURE), Manifest.permission.DUMP, handler);
            gaugeRegistered = true;
        } catch (RuntimeException e) {
            diagnostic("gauge", "Phone battery gauge listener unavailable", true);
        }
        if (power != null) {
            try {
                power.addThermalStatusListener(handler::post, thermalListener);
                thermalRegistered = true;
            } catch (RuntimeException e) {
                diagnostic("thermal-listener", "Thermal notifications unavailable; polling Android status", true);
            }
        }
        drive();
    }

    private void diagnostic(String key, String text, boolean warning) {
        long time = now();
        Long previous = lastLog.get(key);
        if (previous != null && time - previous < 60_000) return;
        lastLog.put(key, time);
        if (warning) Log.w(TAG, text); else Log.i(TAG, text);
    }

    private static final class Lens {
        final PreviewResolution.Catalog streams;
        final int orientation;
        final Range<Integer> aeRate;
        final int nightCompensation;
        final boolean flash;
        final Size lightSize;
        final Map<Integer, Range<Integer>> videoRates = new HashMap<>();
        final SensorZoom sensor;
        private final SensorZoom preCorrection;

        Lens(PreviewResolution.Catalog streams, int orientation, Range<Integer> aeRate, int nightCompensation,
             boolean flash, Size lightSize, CameraCharacteristics capabilities) {
            this.streams = streams;
            this.orientation = orientation;
            this.aeRate = aeRate;
            this.nightCompensation = nightCompensation;
            this.flash = flash;
            this.lightSize = lightSize;
            Float limit = capabilities.get(CameraCharacteristics.SCALER_AVAILABLE_MAX_DIGITAL_ZOOM);
            Rect active = capabilities.get(CameraCharacteristics.SENSOR_INFO_ACTIVE_ARRAY_SIZE);
            sensor = new SensorZoom(active == null ? 0 : active.width(), active == null ? 0 : active.height(), limit);
            Rect raw = null;
            int[] modes = capabilities.get(CameraCharacteristics.DISTORTION_CORRECTION_AVAILABLE_MODES);
            if (modes != null) for (int mode : modes) {
                if (mode != CaptureRequest.DISTORTION_CORRECTION_MODE_OFF) {
                    raw = capabilities.get(CameraCharacteristics.SENSOR_INFO_PRE_CORRECTION_ACTIVE_ARRAY_SIZE);
                    break;
                }
            }
            preCorrection = raw == null || raw.isEmpty() ? null : new SensorZoom(raw.width(), raw.height(), limit);
        }

        SensorZoom sensorFor(Integer correctionMode) {
            return preCorrection != null && correctionMode != null &&
                    correctionMode == CaptureRequest.DISTORTION_CORRECTION_MODE_OFF ? preCorrection : sensor;
        }

        void scanVideoRates(CameraCharacteristics c, StreamConfigurationMap map, Range<Integer>[] rates) {
            Size size = new Size(CameraVideo.WIDTH, CameraVideo.HEIGHT);
            Size[] regular = map.getOutputSizes(android.media.MediaCodec.class);
            if (regular != null && Arrays.asList(regular).contains(size) && rates != null) {
                for (Range<Integer> rate : rates) {
                    int upper = rate.getUpper();
                    if ((upper == 15 || upper == 30) && rate.getLower() == upper) videoRates.put(upper, rate);
                }
            }
            int[] modes = c.get(CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES);
            if (modes == null) return;
            for (int mode : modes) {
                if (mode != CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_CONSTRAINED_HIGH_SPEED_VIDEO) continue;
                if (!Arrays.asList(map.getHighSpeedVideoSizes()).contains(size)) return;
                for (Range<Integer> rate : map.getHighSpeedVideoFpsRangesFor(size)) {
                    if (rate.getLower() == 120 && rate.getUpper() == 120) videoRates.put(60, rate);
                }
            }
        }
    }

    private void scan() {
        lastCatalog = now();
        if (cameras == null) return;
        // Physical IDs can support characteristics without being separately enumerated on Android 10.
        // The allowlist and facing check apply before any open. The framework controls access.
        for (int i = 0; i < IDS.length; i++) {
            lenses[i] = null;
            try {
                CameraCharacteristics c = cameras.getCameraCharacteristics(IDS[i]);
                Integer facing = c.get(CameraCharacteristics.LENS_FACING);
                Integer angle = c.get(CameraCharacteristics.SENSOR_ORIENTATION);
                StreamConfigurationMap map = c.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP);
                if (facing == null || facing != CameraCharacteristics.LENS_FACING_BACK || angle == null ||
                        angle < 0 || angle >= 360 || angle % 90 != 0 || map == null) continue;
                Rect sensor = c.get(CameraCharacteristics.SENSOR_INFO_ACTIVE_ARRAY_SIZE);
                PreviewResolution.Catalog streams = new PreviewResolution.Catalog(
                        sensor == null ? 0 : sensor.width(), sensor == null ? 0 : sensor.height());
                Size[][] groups = {map.getOutputSizes(ImageFormat.YUV_420_888),
                        map.getHighResolutionOutputSizes(ImageFormat.YUV_420_888)};
                for (Size[] sizes : groups) {
                    if (sizes != null) for (Size s : sizes) streams.add(s.getWidth(), s.getHeight());
                }
                if (!streams.supports(PreviewResolution.STANDARD)) continue;
                Range<Integer> ae = null;
                Range<Integer>[] rates = c.get(CameraCharacteristics.CONTROL_AE_AVAILABLE_TARGET_FPS_RANGES);
                if (rates != null) for (Range<Integer> rate : rates) {
                    if (rate.getUpper() >= 5 && (ae == null || rate.getUpper() < ae.getUpper() ||
                            (rate.getUpper().equals(ae.getUpper()) && rate.getLower() < ae.getLower()))) ae = rate;
                }
                Rational step = c.get(CameraCharacteristics.CONTROL_AE_COMPENSATION_STEP);
                Range<Integer> compensation = c.get(CameraCharacteristics.CONTROL_AE_COMPENSATION_RANGE);
                int offset = step == null || compensation == null || !compensation.contains(0) ? 0
                        : NightMode.compensation(step.floatValue(), compensation.getUpper());
                boolean flash = Boolean.TRUE.equals(c.get(CameraCharacteristics.FLASH_INFO_AVAILABLE));
                Size lightSize = null;
                if (flash) {
                    Size[] sizes = map.getOutputSizes(ImageFormat.PRIVATE);
                    if (sizes != null) for (Size size : sizes) {
                        int pixels = lightSize == null ? Integer.MAX_VALUE : lightSize.getWidth() * lightSize.getHeight();
                        if (CameraLight.preferSurface(size.getWidth(), size.getHeight(), pixels)) lightSize = size;
                    }
                }
                lenses[i] = new Lens(streams, angle, ae, offset, flash, lightSize, c);
                if (i == 0) lenses[i].scanVideoRates(c, map, rates);
            } catch (CameraAccessException | RuntimeException e) {
                diagnostic("catalog" + i, "Cannot read capabilities of rear camera " + IDS[i], true);
            }
        }
    }

    @Override public CameraBroker.Reply command(String command) {
        FutureTask<CameraBroker.Reply> task = new FutureTask<>(() -> dispatch(command));
        if (!closing && handler.post(task)) {
            try {
                return task.get(2300, TimeUnit.MILLISECONDS);
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
            } catch (ExecutionException | TimeoutException ignored) {
                // The caller can retry all commands, including mode and selection.
            } finally {
                task.cancel(false);
            }
        }
        return CameraBroker.Reply.json(503, "{\"error\":\"Camera service unavailable\"}");
    }

    private CameraBroker.Reply dispatch(String command) throws JSONException {
        if (closing) return CameraBroker.Reply.json(503, "{\"error\":\"Camera service stopped\"}");
        long time = now();
        if (command.equals("HISTORY")) {
            updateThermal(time);
            CameraBroker.Reply reply = archive.poll();
            drive();
            return reply;
        }
        FrameRequest frame = FrameRequest.parse(command);
        VideoRequest video = VideoRequest.parse(command);
        if (video != null) {
            if ((!policy.videoViewing(time) || !policy.viewing(time)) && active != null) drive();
            if (video.generation == generation && videoEligible(time, updateThermal(time))) policy.renewVideo(time);
        } else if (frame != null) {
            // A clock jump through device sleep can expire the lease before the watchdog runs.
            if (!policy.viewing(time) && active != null) drive();
            if (frame.matches(IDS[selected], generation)) policy.renew(time);
        } else if (command.equals("LIGHT on") || command.equals("LIGHT off")) {
            checkLight(time, updateThermal(time));
            light.set(command.equals("LIGHT on"), time);
        } else if (command.startsWith("SELECT ")) {
            int index = Arrays.asList(IDS).indexOf(command.substring(7));
            if (index < 0) return CameraBroker.Reply.json(400, "{\"error\":\"Unknown rear camera\"}");
            if (lenses[index] == null && time - lastCatalog >= 15_000) scan();
            if (lenses[index] == null) return CameraBroker.Reply.json(503, "{\"error\":\"Rear camera unavailable\"}");
            if (selected != index) {
                selected = index;
                diagnostic("select" + index, "Selected rear camera " + IDS[index], false);
                sourceChanged();
            }
        } else if (command.startsWith("RESOLUTION ")) {
            PreviewResolution desired = PreviewResolution.parse(command.substring(11));
            if (desired == null) return CameraBroker.Reply.json(400, "{\"error\":\"Invalid resolution\"}");
            if (resolution != desired) {
                resolution = desired;
                sourceChanged();
            }
        } else if (command.startsWith("FPS ")) {
            int desired = Integer.parseInt(command.substring(4)); // Broker admits only the supported choices.
            CapturePolicy.RateChange change = policy.setMaxFps(desired, inVideo());
            if (change == CapturePolicy.RateChange.REOPEN) sourceChanged();
            else if (change == CapturePolicy.RateChange.KEEP_JPEG) {
                // The camera, its measured lighting, and any confirmed torch turn still belong to the same lens.
                videoRetryAt = 0;
                clearDeliveredMedia();
            }
        } else if (command.startsWith("ZOOM ")) {
            int desired = Integer.parseInt(command.substring(5)); // The broker admits only 1–4.
            if (zoom != desired) {
                zoom = desired;
                sourceChanged();
            }
        } else if (command.startsWith("ROTATE ")) {
            int degrees = CameraBroker.mountRotation(command);
            if (degrees < 0) return CameraBroker.Reply.json(400, "{\"error\":\"Invalid mounting angle\"}");
            if (degrees != mountRotation) {
                mountRotation = degrees;
                if (inVideo()) sourceChanged(); else clearResults();
            }
        } else if (command.startsWith("NIGHT ")) {
            String mode = command.substring(6);
            if (!night.mode().equals(mode)) {
                if (inVideo()) sourceChanged(); else invalidate();
                night.select(mode);
            }
        } else if (command.startsWith("MODE ")) {
            policy.setAlways(command.equals("MODE always"));
        }
        drive();
        time = now();
        // All camera mutations and this comparison run on the same handler. drive() may have
        // invalidated the prior image, including when a request renewed an expired lease.
        if (video != null) {
            if (video.generation != generation) return status(409, time);
            if (inVideo() && state.equals("live") && active.video != null) {
                byte[] group = active.video.frames.newest(video.after, time);
                if (group != null) return new CameraBroker.Reply(200, group);
            }
            return status(503, time);
        }
        if (frame != null && !frame.matches(IDS[selected], generation)) return status(409, time);
        if (frame != null && inVideo()) return status(503, time, "Fast video is in use");
        if (frame != null && state.equals("live") && jpeg != null
                && CapturePolicy.freshFrame(jpegAt, time, capturePeriod(time))) {
            return new CameraBroker.Reply(200, jpeg);
        }
        return status(frame != null ? 503 : 200, time);
    }

    private CameraBroker.Reply status(int code, long time) throws JSONException {
        return status(code, time, null);
    }

    private CameraBroker.Reply status(int code, long time, String error) throws JSONException {
        JSONArray list = new JSONArray();
        for (int i = 0; i < IDS.length; i++) {
            Lens lens = lenses[i];
            JSONArray choices = new JSONArray();
            if (lens != null) for (PreviewResolution option : PreviewResolution.values()) {
                if (lens.streams.supports(option)) choices.put(option.token);
            }
            PreviewResolution.Stream nativeSize = lens == null ? null : lens.streams.select(PreviewResolution.MAX);
            PreviewResolution.Stream wideSize = lens == null ? null : lens.streams.select(PreviewResolution.UHD);
            list.put(new JSONObject().put("id", IDS[i]).put("name", NAMES[i]).put("available", lens != null)
                    .put("nativeWidth", nativeSize == null ? 0 : nativeSize.width)
                    .put("nativeHeight", nativeSize == null ? 0 : nativeSize.height)
                    .put("wideWidth", wideSize == null ? 0 : wideSize.width)
                    .put("wideHeight", wideSize == null ? 0 : wideSize.height)
                    .put("resolutions", choices).put("maxZoom", lens == null ? 1 : lens.sensor.maximum));
        }
        boolean resultFresh = state.equals("live") && detectionAt >= 0 &&
                time - detectionAt < Math.max(3000, 2 * policy.detectionPeriod(time));
        String detection = "pending";
        if (inVideo()) detection = "paused";
        else if (state.equals("live") && time < detectorRetry) detection = "unavailable";
        else if (resultFresh) detection = boxes == null ? "unavailable" : boxes.length() == 0 ? "clear" : "person";
        Double temperature = policy.temperatureC(time);
        Lens lens = lenses[selected];
        PreviewResolution.Stream stream = active != null && !active.cancelled ? active.stream
                : lens == null ? null : lens.streams.select(archive.wanted(time) && !policy.viewing(time) ? PreviewResolution.HD : policy.streamCeiling(resolution, time));
        int effective = state.equals("live") ? Math.min(previewWidth, previewHeight)
                : stream == null ? 0 : stream.previewShortEdge();
        JSONObject data = new JSONObject().put("state", state).put("mode", policy.mode())
                .put("maxFps", Integer.toString(policy.maxFps()))
                .put("videoEligible", videoEligible(time, policy.thermal(time)))
                .put("videoActive", inVideo() && active.request != null)
                .put("videoRotation", rotation(lens))
                .put("night", night.mode()).put("nightActive", state.equals("live") && night.active())
                .put("rotation", Integer.toString(mountRotation))
                .put("resolution", resolution.token).put("effectiveResolution", Integer.toString(effective))
                .put("zoom", Integer.toString(zoom)).put("effectiveZoom", Integer.toString(lens == null ? 1 : lens.sensor.effective(zoom)))
                .put("appliedZoom", appliedZoom == null ? JSONObject.NULL : appliedZoom)
                .put("light", light.state()).put("lightAvailable", lens != null && lens.flash)
                .put("lightSeconds", light.seconds(time))
                .put("width", state.equals("live") ? previewWidth : 0).put("height", state.equals("live") ? previewHeight : 0)
                .put("selected", IDS[selected]).put("generation", generation).put("lenses", list).put("thermal", policy.thermal(time))
                .put("tempC", temperature == null ? JSONObject.NULL : temperature)
                .put("fps", state.equals("live") ? Math.round(fps * 10.0) / 10.0 : 0)
                .put("detection", detection).put("boxes", resultFresh && boxes != null ? boxes : new JSONArray());
        if (light.reason() != null) data.put("lightReason", light.reason());
        if (message != null) data.put("message", message);
        if (error != null) data.put("error", error);
        else if (code == 409) data.put("error", "Camera selection or preview changed");
        else if (code != 200) data.put("error", message == null ? "Waiting for a fresh camera frame" : message);
        return CameraBroker.Reply.json(code, data.toString());
    }

    private void pollPower(long time) {
        if (lastPowerPoll >= 0 && time - lastPowerPoll < CapturePolicy.ANDROID_SAMPLE_MS) return;
        lastPowerPoll = time;
        try {
            policy.androidThermal(power == null ? -1 : power.getCurrentThermalStatus(), time);
        } catch (RuntimeException e) {
            policy.androidThermal(-1, time);
        }
    }

    private String updateThermal(long time) {
        pollPower(time);
        String thermal = policy.thermal(time);
        archiveAllowedUntil = policy.archiveAllowedUntil(time, thermal);
        thermalAllowedUntil = policy.audioAllowedUntil(time, thermal);
        return thermal;
    }

    private void checkLight(long time, String thermal) {
        Lens lens = lenses[selected];
        boolean ready = active != null && !active.cancelled && active.request != null && sampleAt >= 0
                && CapturePolicy.freshFrame(sampleAt, time, capturePeriod(time));
        light.check(time, lens != null && lens.flash, policy.viewing(time), thermal,
                ready, ready && (active.lightReader != null || inVideo()));
    }

    private int rotation(Lens lens) {
        if (lens == null) return 0;
        int display = window == null ? 0 : window.getDefaultDisplay().getRotation() * 90;
        return (lens.orientation - display + mountRotation + 360) % 360;
    }

    private boolean inVideo() { return active != null && !active.cancelled && active.videoFps != 0; }

    private boolean videoEligible(long time, String thermal) {
        int rate = policy.maxFps();
        return selected == 0 && lenses[0] != null && lenses[0].videoRates.containsKey(rate)
                && videoEncoders.containsKey(rate) && "normal".equals(thermal) && time >= videoRetryAt
                && app.checkSelfPermission(Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED
                && !night.requiresJpeg(viewerNightSample && policy.viewing(time))
                && (inVideo() || (!light.wanted() && !light.stopping()));
    }

    private void keepAwake(boolean needed, long time) {
        if (power == null) return;
        try {
            if (!needed) {
                if (captureWake != null && captureWake.isHeld()) captureWake.release();
                wakeRenewed = -1;
            } else if (wakeRenewed < 0 || time - wakeRenewed >= 5000) {
                if (captureWake == null) {
                    captureWake = power.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "VsmartCamera:capture");
                    captureWake.setReferenceCounted(false);
                }
                captureWake.acquire(15_000);
                wakeRenewed = time;
            }
        } catch (RuntimeException e) {
            diagnostic("wakelock", "Camera wake lock unavailable", true);
        }
    }

    private void drive() {
        handler.removeCallbacks(tick);
        if (closing) return;
        long time = now();
        String thermal = updateThermal(time);
        checkLight(time, thermal);
        if (!videoEligible(time, thermal)) policy.releaseVideo();
        if (!thermal.equals(lastThermal)) {
            diagnostic("thermal-" + thermal, "Camera thermal state " + thermal, thermal.equals("hot"));
            lastThermal = thermal;
        }
        if (active != null && active.cancelled) {
            if (active.events.delivery.retireIfSilent(time)) {
                diagnostic("silent" + active.id, "Retiring unanswered open for rear camera " + active.id, true);
                active = null;
            } else {
                active.closeDevice(time);
            }
        }
        if (!policy.viewing(time)) { jpeg = null; jpegAt = -1; encoder = null; viewerNightSample = false; }
        message = null;
        if (!policy.wanted(time) && !archive.wanted(time)) {
            state = "idle";
            resetRetry();
        } else if (thermal.equals("hot")) {
            state = "cooling";
            message = "Cooling down";
        } else if (thermal.equals("unknown")) {
            state = "unavailable";
            message = "Waiting for fresh temperature readings";
        } else if (app.checkSelfPermission(Manifest.permission.CAMERA) != PackageManager.PERMISSION_GRANTED) {
            state = "unavailable";
            message = "Camera permission required on the phone";
            diagnostic("permission", "Android camera permission is missing", true);
        } else {
            if (lenses[selected] == null && time - lastCatalog >= 15_000) scan();
            if (lenses[selected] == null) {
                state = "unavailable";
                message = "Selected rear camera unavailable";
                diagnostic("missing" + selected, "No usable stream for rear camera " + IDS[selected], true);
            } else {
                int videoFps = policy.videoViewing(time) ? policy.maxFps() : 0;
                PreviewResolution.Stream stream = videoFps != 0
                        ? new PreviewResolution.Stream(CameraVideo.WIDTH, CameraVideo.HEIGHT, PreviewResolution.HD)
                        : lenses[selected].streams.select(archive.wanted(time) && !policy.viewing(time) ? PreviewResolution.HD : policy.streamCeiling(resolution, time));
                // A returning viewer renews the lease before this reconfiguration. The first old-generation
                // frame request receives the new generation and the next one can use the HD session.
                if (active != null && !active.cancelled && (active.stream.resolution != stream.resolution
                        || active.videoFps != videoFps || (inVideo() && active.videoRotation != rotation(active.lens)))) active.cancel();
                if (active == null && time >= nextRetry) open(stream, videoFps);
                if (active != null && !active.cancelled) active.pump(time);
                keepAwake(active != null && !active.cancelled, time);
                if (cameraProblem != null) {
                    state = "unavailable";
                    message = cameraProblem;
                } else if (sampleAt >= 0 && CapturePolicy.freshFrame(sampleAt, time, capturePeriod(time))) {
                    state = "live";
                } else {
                    state = "starting";
                }
                schedule(time);
                return;
            }
        }
        if (active != null && !active.cancelled) active.cancel();
        keepAwake(false, time);
        if (sampleAt >= 0 || detectionStarted >= 0) invalidate();
        if (archive.wanted(time) || policy.wanted(time) || active != null) schedule(time);
        else handler.postDelayed(tick, CapturePolicy.ANDROID_SAMPLE_MS); // Idle intercom needs fresh heat readings.
    }

    private int capturePeriod(long time) {
        if (inVideo()) return 1000 / active.videoFps;
        if (archive.wanted(time) && !policy.viewing(time)) {
            return CapturePolicy.archivePeriod(night.active());
        }
        PreviewResolution rate = resolution.ordinal() >= PreviewResolution.QHD.ordinal() ? resolution : active.stream.resolution;
        int period = policy.capturePeriod(time, rate);
        return night.active() ? Math.max(334, period) : period;
    }

    private void schedule(long time) {
        long delay = 1000;
        if (active != null && !active.cancelled && active.videoFps == 0 && active.request != null && !active.pending) {
            delay = Math.min(delay, Math.max(1, active.requestedAt + capturePeriod(time) - time));
        }
        if (active != null && !active.cancelled) delay = Math.min(delay, Math.max(1, light.deadline() - time));
        handler.postDelayed(tick, delay);
    }

    private void resetRetry() { cameraProblem = null; nextRetry = 0; retryDelay = 2000; }

    private void sourceChanged() {
        policy.releaseVideo();
        videoRetryAt = 0;
        resetRetry();
        if (active != null && !active.cancelled) active.cancel();
        else invalidate();
    }

    private void invalidate() {
        night.resetScene();
        viewerNightSample = false;
        clearResults();
    }

    private void clearDeliveredMedia() {
        generation = (generation + 1) & FrameRequest.MAX_GENERATION;
        jpegAt = detectionStarted = detectionAt = -1;
        jpeg = null;
        boxes = null;
    }

    private void clearResults() {
        clearDeliveredMedia();
        sampleAt = -1;
        fps = 0;
        frameRotation = -1;
        previewWidth = previewHeight = 0;
        encoder = null;
        appliedZoom = null;
    }

    private void recordFailure(String id, String problem) {
        cameraProblem = problem;
        nextRetry = now() + retryDelay;
        retryDelay = Math.min(30_000, 2 * retryDelay);
        diagnostic("fault-" + id + problem, problem + " (rear " + id + ")", true);
    }

    private void open(PreviewResolution.Stream stream, int videoFps) {
        Capture c = new Capture(IDS[selected], lenses[selected], stream, zoom, videoFps);
        OpenDelivery<Capture> delivery = OpenDelivery.reserve(c, OPEN_SLOTS, now());
        if (delivery == null) {
            recordFailure(c.id, "Waiting for Android camera service");
            return;
        }
        active = c;
        cameraProblem = null;
        DeviceEvents events = new DeviceEvents(delivery);
        c.events = events;
        CameraManager manager = cameras;
        String id = c.id;
        Executor main = app.getMainExecutor();
        try {
            // Vendor openCamera can itself block. Status, battery, and the idle watchdog stay responsive.
            opener.execute(() -> events.open(manager, id, main));
        } catch (RejectedExecutionException e) {
            events.refused();
        }
    }

    // The Android callbacks arrive on the process main executor even if this engine has shut down.
    // A detached callback immediately closes its own late handle without visiting a new session.
    private static final class DeviceEvents extends CameraDevice.StateCallback {
        final OpenDelivery<Capture> delivery;
        DeviceEvents(OpenDelivery<Capture> delivery) { this.delivery = delivery; }

        void open(CameraManager manager, String id, Executor main) {
            if (delivery.target() == null) { delivery.arrived(); return; }
            try { manager.openCamera(id, main, this); }
            catch (CameraAccessException | RuntimeException e) { refused(); }
        }

        void refused() {
            Capture owner = delivery.arrived();
            if (owner == null) return;
            owner.post(() -> {
                if (delivery.target() != owner) return;
                delivery.detach();
                owner.openFailed();
            });
        }

        private static void closeLate(CameraDevice camera, boolean alreadyClosed) {
            if (!alreadyClosed) {
                try { camera.close(); } catch (RuntimeException ignored) { }
            }
        }

        private void route(CameraDevice camera, boolean alreadyClosed, Consumer<Capture> event) {
            Capture owner = delivery.arrived();
            if (owner != null && owner.post(() -> {
                if (delivery.target() == owner) event.accept(owner);
                else closeLate(camera, alreadyClosed);
            })) return;
            closeLate(camera, alreadyClosed);
        }

        @Override public void onOpened(CameraDevice camera) { route(camera, false, c -> c.onOpened(camera)); }
        @Override public void onDisconnected(CameraDevice camera) { route(camera, false, c -> c.onDisconnected(camera)); }
        @Override public void onError(CameraDevice camera, int error) { route(camera, false, c -> c.onError(camera, error)); }
        @Override public void onClosed(CameraDevice camera) { route(camera, true, c -> c.onClosed(camera)); }
    }

    private final class Capture extends CameraDevice.StateCallback {
        final String id;
        final Lens lens;
        final PreviewResolution.Stream stream;
        final int zoom;
        final int videoFps, videoRotation;
        CameraVideo video;
        long lastVideoZoomAt = -1000;
        SensorZoom cropSensor;
        final long openedAt = now();
        long videoReadyAt = openedAt;
        DeviceEvents events;
        CameraDevice device;
        ImageReader reader;
        ImageReader lightReader;
        CameraCaptureSession session;
        CaptureRequest.Builder builder;
        CaptureRequest request;
        int appliedCompensation = -1;
        boolean requestedTorch;
        long submittedLightRevision = -1;
        long requestedAt = -1;
        boolean pending;
        boolean cancelled;
        long lastClose = -1;

        Capture(String id, Lens lens, PreviewResolution.Stream stream, int zoom, int videoFps) {
            this.id = id;
            this.lens = lens;
            this.stream = stream;
            this.zoom = zoom;
            this.videoFps = videoFps;
            this.videoRotation = rotation(lens);
        }

        boolean post(Runnable callback) { return handler.post(callback); }

        void openFailed() {
            if (active != this) return;
            active = null;
            if (!cancelled) fail("Could not open rear camera"); else drive();
        }

        void fail(String problem) {
            if (cancelled) return;
            if (videoFps != 0) {
                policy.releaseVideo();
                videoRetryAt = now() + 30_000;
                diagnostic("fast-video-" + problem, problem + " (fast video)", true);
                resetRetry(); // A failed video encoder must not delay the JPEG fallback.
            } else recordFailure(id, problem);
            cancel();
            handler.post(tick);
        }

        void cancel() {
            if (!cancelled) {
                cancelled = true;
                light.stop(now());
                invalidate();
                release(session);
                if (video != null) {
                    closeDevice(now());
                    release(video);
                    video = null;
                }
                release(reader);
                release(lightReader);
                releaseDetector();
            }
            closeDevice(now());
            // When open is pending, onOpened/onError will close the device.
            // Keep this slot until onClosed before any other lens may open.
        }

        void closeDevice(long time) {
            if (device == null || (lastClose >= 0 && time - lastClose < HAL_TIMEOUT_MS)) return;
            lastClose = time;
            release(device);
        }

        void release(AutoCloseable resource) {
            if (resource == null) return;
            try { resource.close(); }
            catch (Exception e) { diagnostic("release" + id, "Android camera close failed (rear " + id + ")", true); }
        }

        @Override public void onOpened(CameraDevice camera) {
            device = camera;
            videoReadyAt = now();
            drive();
            if (cancelled || closing) { cancel(); return; }
            diagnostic("open" + id, "Opened rear camera " + id + " at " + stream.width + "x" + stream.height, false);
            if (videoFps != 0) { configureVideo(); return; }
            try {
                reader = ImageReader.newInstance(stream.width, stream.height, ImageFormat.YUV_420_888, 2);
                reader.setOnImageAvailableListener(this::image, handler);
            } catch (RuntimeException e) {
                fail("Could not create camera stream");
                return;
            }
            if (lens.lightSize != null) {
                try {
                    lightReader = ImageReader.newInstance(lens.lightSize.getWidth(), lens.lightSize.getHeight(),
                            ImageFormat.PRIVATE, 2, HardwareBuffer.USAGE_GPU_SAMPLED_IMAGE);
                    lightReader.setOnImageAvailableListener(this::drainLightImage, handler);
                } catch (RuntimeException e) {
                    release(lightReader);
                    lightReader = null;
                }
            }
            configureSession();
        }

        void configureVideo() {
            try {
                video = new CameraVideo(videoEncoders.get(videoFps), videoFps, handler, new CameraVideo.Listener() {
                    @Override public void published(long time) {
                        if (cancelled || closing || active != Capture.this) return;
                        if (policy.videoViewing(time) && videoEligible(time, updateThermal(time))) {
                            sampleAt = time;
                            fps = video.frames.fps();
                            archive.group(video.frames.newest(0,time),time,videoRotation);
                            frameRotation = videoRotation;
                            previewWidth = CameraVideo.WIDTH;
                            previewHeight = CameraVideo.HEIGHT;
                            resetRetry();
                        }
                        drive();
                    }
                    @Override public void failed() { fail("Hardware video encoder failed"); }
                });
                CameraCaptureSession.StateCallback callback = new CameraCaptureSession.StateCallback() {
                    @Override public void onConfigured(CameraCaptureSession configured) {
                        if (cancelled || closing) { release(configured); return; }
                        session = configured;
                        videoReadyAt = now();
                        try {
                            builder = captureBuilder(video.surface, CameraDevice.TEMPLATE_RECORD, lens.videoRates.get(videoFps));
                            cropSensor = lens.sensorFor(builder.get(CaptureRequest.DISTORTION_CORRECTION_MODE));
                            drive();
                        } catch (CameraAccessException | RuntimeException e) { fail("Could not configure video request"); }
                    }
                    @Override public void onConfigureFailed(CameraCaptureSession failed) {
                        release(failed);
                        fail("Could not configure video session");
                    }
                };
                if (videoFps == 60) {
                    device.createConstrainedHighSpeedCaptureSession(Collections.singletonList(video.surface), callback, handler);
                } else {
                    device.createCaptureSession(Collections.singletonList(video.surface), callback, handler);
                }
            } catch (IOException | CameraAccessException | RuntimeException e) { fail("Could not start hardware video"); }
        }

        void configureSession() {
            try {
                device.createCaptureSession(lightReader == null ? Collections.singletonList(reader.getSurface())
                                : Arrays.asList(reader.getSurface(), lightReader.getSurface()),
                        new CameraCaptureSession.StateCallback() {
                            @Override public void onConfigured(CameraCaptureSession configured) {
                                if (cancelled || closing) { release(configured); return; }
                                session = configured;
                                try {
                                    builder = previewBuilder(reader.getSurface());
                                    cropSensor = lens.sensorFor(builder.get(CaptureRequest.DISTORTION_CORRECTION_MODE));
                                    prepareRequest();
                                    drive();
                                } catch (CameraAccessException | RuntimeException e) {
                                    fail("Could not configure camera request");
                                }
                            }
                            @Override public void onConfigureFailed(CameraCaptureSession failed) {
                                release(failed);
                                configurationFailed();
                            }
                        }, handler);
            } catch (CameraAccessException | RuntimeException e) {
                configurationFailed();
            }
        }

        void configurationFailed() {
            if (cancelled || closing) return;
            if (lightReader == null) { fail("Could not configure camera stream"); return; }
            // Some HALs support native YUV or a small preview separately but reject the pair.
            diagnostic("light-stream" + id, "Camera light output unavailable with this rear camera stream", true);
            release(lightReader);
            lightReader = null;
            configureSession();
        }

        CaptureRequest.Builder previewBuilder(Surface target) throws CameraAccessException {
            return captureBuilder(target, CameraDevice.TEMPLATE_PREVIEW, lens.aeRate);
        }

        CaptureRequest.Builder captureBuilder(Surface target, int template, Range<Integer> rate) throws CameraAccessException {
            CaptureRequest.Builder settings = device.createCaptureRequest(template);
            settings.addTarget(target);
            SensorZoom sensor = lens.sensorFor(settings.get(CaptureRequest.DISTORTION_CORRECTION_MODE));
            int[] region = sensor.crop(zoom);
            if (region != null) settings.set(CaptureRequest.SCALER_CROP_REGION,
                    new Rect(region[0], region[1], region[2], region[3]));
            if (rate != null) settings.set(CaptureRequest.CONTROL_AE_TARGET_FPS_RANGE, rate);
            settings.set(CaptureRequest.CONTROL_AE_MODE, CaptureRequest.CONTROL_AE_MODE_ON);
            return settings;
        }

        @Override public void onDisconnected(CameraDevice camera) {
            device = camera;
            if (cancelled || closing) cancel(); else fail("Camera disconnected");
        }

        @Override public void onError(CameraDevice camera, int error) {
            device = camera;
            if (cancelled || closing) cancel(); else fail("Android camera error " + error);
        }

        @Override public void onClosed(CameraDevice camera) {
            if (!cancelled) fail("Camera closed unexpectedly");
            events.delivery.detach();
            if (active == this) {
                light.closed();
                active = null;
            }
            drive();
        }

        void prepareRequest() {
            int offset = night.active() ? lens.nightCompensation : 0;
            boolean torch = light.wanted();
            if (request != null && appliedCompensation == offset && requestedTorch == torch) return;
            if (lens.nightCompensation > 0) builder.set(CaptureRequest.CONTROL_AE_EXPOSURE_COMPENSATION, offset);
            if (lens.flash) builder.set(CaptureRequest.FLASH_MODE,
                    torch ? CaptureRequest.FLASH_MODE_TORCH : CaptureRequest.FLASH_MODE_OFF);
            request = builder.build();
            appliedCompensation = offset;
            requestedTorch = torch;
        }

        void drainLightImage(ImageReader from) {
            if (cancelled || closing || from != lightReader) return;
            try (Image ignored = from.acquireLatestImage()) {
                // Private buffers hold the torch between sampled frames and have no CPU image planes.
            } catch (RuntimeException e) {
                if (light.wanted() || light.stopping()) closeLightSession();
            }
        }

        void closeLightSession() {
            light.failed(now());
            cancel(); // Closing the owner also extinguishes the torch if an OFF result was lost.
            handler.post(tick);
        }

        void lightResult(long version, boolean on, TotalCaptureResult result) {
            if (cancelled || closing || active != this || version != light.revision()) return;
            Integer mode = result.get(CaptureResult.FLASH_MODE);
            Integer flash = result.get(CaptureResult.FLASH_STATE);
            boolean fired = flash != null && flash == CaptureResult.FLASH_STATE_FIRED;
            boolean applied = on ? fired && (mode == null || mode == CaptureResult.FLASH_MODE_TORCH)
                    : mode != null && mode == CaptureResult.FLASH_MODE_OFF && !fired
                      && (flash == null || flash != CaptureResult.FLASH_STATE_PARTIAL);
            light.result(version, applied, now());
            if (version != light.revision()) drive();
        }

        void submitLight(long time) {
            if (light.needsClose(time)) {
                diagnostic("light-off" + id, "Closing rear camera after unconfirmed light off", true);
                closeLightSession();
                return;
            }
            final long version = light.revision();
            final boolean on = light.wanted();
            if ((!on && !light.stopping()) || version == submittedLightRevision) return;
            submittedLightRevision = version;
            try {
                if (!on) session.stopRepeating();
                CaptureRequest.Builder hold = previewBuilder(lightReader.getSurface());
                hold.set(CaptureRequest.FLASH_MODE, on ? CaptureRequest.FLASH_MODE_TORCH : CaptureRequest.FLASH_MODE_OFF);
                if (lens.nightCompensation > 0 && night.active())
                    hold.set(CaptureRequest.CONTROL_AE_EXPOSURE_COMPENSATION, lens.nightCompensation);
                CameraCaptureSession.CaptureCallback callback = new CameraCaptureSession.CaptureCallback() {
                    @Override public void onCaptureCompleted(CameraCaptureSession s, CaptureRequest r, TotalCaptureResult result) {
                        lightResult(version, on, result);
                    }

                    @Override public void onCaptureFailed(CameraCaptureSession s, CaptureRequest r, CaptureFailure f) {
                        // A failed single OFF still allows a paced OFF exposure to report before the deadline.
                        if (on && !cancelled && !closing && active == Capture.this && version == light.revision()) closeLightSession();
                    }
                };
                // Only the small private output repeats. Image conversion, JPEG and inference stay on the paced YUV stream.
                if (on) session.setRepeatingRequest(hold.build(), callback, handler);
                else session.capture(hold.build(), callback, handler);
            } catch (CameraAccessException | RuntimeException e) {
                closeLightSession();
            }
        }

        void pump(long time) {
            if (videoFps != 0) { pumpVideo(time); return; }
            if (request != null) {
                submitLight(time);
                if (cancelled) return;
            }
            if (request == null || pending) {
                long since = request == null ? openedAt : requestedAt;
                if (time - since >= HAL_TIMEOUT_MS) fail("Camera timed out");
                return;
            }
            if (requestedAt >= 0 && time - requestedAt < capturePeriod(time)) return;
            try {
                prepareRequest();
                pending = true;
                requestedAt = time;
                long expected = generation;
                long offRevision = light.offFrameRevision(requestedTorch);
                // Single requests keep the sensor/ISP from producing discarded full-rate preview frames.
                session.capture(request, new CameraCaptureSession.CaptureCallback() {
                    @Override public void onCaptureCompleted(CameraCaptureSession s, CaptureRequest r, TotalCaptureResult result) {
                        if (offRevision >= 0) lightResult(offRevision, false, result);
                        if (cancelled || closing || active != Capture.this || expected != generation) return;
                        measuredZoom(result);
                    }

                    @Override public void onCaptureFailed(CameraCaptureSession s, CaptureRequest r, CaptureFailure f) {
                        fail("Camera capture failed");
                    }
                }, handler);
            } catch (CameraAccessException | RuntimeException e) {
                fail("Could not submit camera capture");
            }
        }

        void measuredZoom(TotalCaptureResult result) {
            Rect crop = result.get(CaptureResult.SCALER_CROP_REGION);
            Integer correction = result.get(CaptureResult.DISTORTION_CORRECTION_MODE);
            SensorZoom sensor = correction == null ? cropSensor : lens.sensorFor(correction);
            appliedZoom = crop == null ? null : sensor.measured(crop.left, crop.top, crop.right, crop.bottom);
        }

        void pumpVideo(long time) {
            // Slow device opens, session configuration, and first GOP each have a full response window.
            if (time - (sampleAt >= 0 ? sampleAt : videoReadyAt) >= HAL_TIMEOUT_MS) {
                fail("No fresh complete video frames");
                return;
            }
            if (builder == null) return;
            if (light.needsClose(time)) { closeLightSession(); return; }
            final long version = light.revision();
            if (request != null && submittedLightRevision == version) return;
            final boolean on = light.wanted();
            submittedLightRevision = version;
            try {
                prepareRequest();
                CameraCaptureSession.CaptureCallback callback = new CameraCaptureSession.CaptureCallback() {
                    @Override public void onCaptureCompleted(CameraCaptureSession s, CaptureRequest r, TotalCaptureResult result) {
                        if (cancelled || closing || active != Capture.this) return;
                        if (on || light.stopping()) lightResult(version, on, result);
                        long completed = now();
                        if (completed - lastVideoZoomAt >= 1000) {
                            lastVideoZoomAt = completed;
                            measuredZoom(result);
                        }
                    }
                    @Override public void onCaptureFailed(CameraCaptureSession s, CaptureRequest r, CaptureFailure failure) {
                        if (!cancelled && !closing && submittedLightRevision == version) fail("Video capture failed");
                    }
                };
                if (videoFps == 60) {
                    CameraConstrainedHighSpeedCaptureSession fast = (CameraConstrainedHighSpeedCaptureSession) session;
                    fast.setRepeatingBurst(fast.createHighSpeedRequestList(request), callback, handler);
                } else session.setRepeatingRequest(request, callback, handler);
            } catch (CameraAccessException | RuntimeException e) { fail("Could not submit video capture"); }
        }

        void image(ImageReader from) {
            if (cancelled || closing) return;
            // Check policy before accessing the image. drive() may release the reader.
            drive();
            if (cancelled || !pending) return;
            long taken = requestedAt;
            pending = false;
            try (Image image = from.acquireLatestImage()) {
                if (image == null) return;
                int angle = rotation(lens);
                if (frameRotation != -1 && angle != frameRotation) invalidate();
                Image.Plane[] planes = image.getPlanes();
                ByteBuffer[] data = new ByteBuffer[3];
                int[] rows = new int[3], pixels = new int[3];
                for (int i = 0; i < 3; i++) {
                    data[i] = planes[i].getBuffer();
                    rows[i] = planes[i].getRowStride();
                    pixels[i] = planes[i].getPixelStride();
                }
                Rect crop = image.getCropRect();
                long time = now();
                boolean wasNight = night.active();
                PreviewYuv preview = PreviewYuv.read(data, rows, pixels,
                        crop.left, crop.top, crop.width(), crop.height(), angle, stream.resolution, night, time);
                viewerNightSample = policy.viewing(time);
                if (wasNight != night.active()) clearResults();
                frameRotation = angle;
                previewWidth = preview.width;
                previewHeight = preview.height;
                archive.offer(preview, time);
                if (policy.viewing(time)) {
                    YuvImage yuv = new YuvImage(preview.nv21, ImageFormat.NV21, preview.width, preview.height, null);
                    Rect bounds = new Rect(0, 0, preview.width, preview.height);
                    if (encoder == null) encoder = new PreviewYuv.JpegBuffer();
                    encoder.reset();
                    boolean complete = yuv.compressToJpeg(bounds, 68, encoder);
                    if (encoder.overflowed()) {
                        // Rare high-entropy native frames can exceed the bridge limit at the usual quality.
                        time = now();
                        updateThermal(time);
                        if (closing || time >= thermalAllowedUntil || !policy.viewing(time)) {
                            handler.post(tick);
                            return;
                        }
                        encoder.reset();
                        complete = yuv.compressToJpeg(bounds, 45, encoder);
                    }
                    byte[] frame = complete ? encoder.frame() : null;
                    if (frame == null) {
                        fail("Camera preview encoding failed");
                        return;
                    }
                    jpeg = frame;
                    jpegAt = taken;
                }
                if (sampleAt >= 0 && taken > sampleAt) {
                    double intervalFps = 1000.0 / (taken - sampleAt);
                    fps = fps == 0 ? intervalFps : 0.7 * fps + 0.3 * intervalFps;
                }
                sampleAt = taken;
                resetRetry();
                time = now();
                updateThermal(time);
                if (!closing && time < thermalAllowedUntil && policy.wanted(time) && !detecting && time >= detectorRetry
                        && (detectionStarted < 0 || taken - detectionStarted >= policy.detectionPeriod(time))) {
                    detect(preview, taken);
                }
            } catch (RuntimeException e) {
                fail("Could not read camera preview");
                return;
            }
            drive();
        }
    }

    private void closeDetector() {
        if (detector == null) return;
        try { detector.close(); }
        catch (RuntimeException | LinkageError ignored) { }
        finally { detector = null; }
    }

    private void releaseDetector() {
        if (!inference.isShutdown() && releaseQueued.compareAndSet(false, true)) {
            inference.execute(() -> {
                releaseQueued.set(false);
                closeDetector();
            });
        }
    }

    private void detect(PreviewYuv preview, long taken) {
        long expected = generation;
        detecting = true;
        detectionStarted = taken;
        inference.execute(() -> {
            JSONArray result = null;
            try {
                if (!closing && expected == generation) {
                    if (detector == null) detector = new PersonDetector(app);
                    if (!closing && expected == generation) {
                        result = detector.detect(preview.nv21, preview.width, preview.height, 0);
                    }
                }
            } catch (RuntimeException | LinkageError e) {
                // Report detector availability in status, never log detections or frame data.
                closeDetector();
            } finally {
                if (closing || expected != generation) closeDetector();
            }
            final JSONArray found = result;
            handler.post(() -> {
                detecting = false;
                if (closing || expected != generation) return;
                detectionAt = taken;
                boxes = found;
                if (found == null) {
                    detectorRetry = now() + 30_000;
                    diagnostic("inference", "Person detector unavailable", true);
                } else {
                    detectorRetry = 0;
                }
            });
        });
    }

    synchronized void shutdown() {
        if (closing) return;
        closing = true;
        handler.post(() -> {
            handler.removeCallbacks(tick);
            try { if (batteryRegistered) app.unregisterReceiver(batteryReceiver); }
            catch (RuntimeException e) { diagnostic("battery-stop", "Battery listener cleanup failed", true); }
            try { if (gaugeRegistered) app.unregisterReceiver(gaugeReceiver); }
            catch (RuntimeException e) { diagnostic("gauge-stop", "Gauge listener cleanup failed", true); }
            try { if (thermalRegistered) power.removeThermalStatusListener(thermalListener); }
            catch (RuntimeException e) { diagnostic("thermal-stop", "Thermal listener cleanup failed", true); }
            keepAwake(false, now());
            invalidate();
            archive.shutdown();
            releaseDetector();
            inference.shutdown();
            if (active != null) {
                active.cancel();
                active.events.delivery.detach();
                active = null;
            }
            opener.shutdownNow();
            thread.quitSafely();
        });
    }
}
