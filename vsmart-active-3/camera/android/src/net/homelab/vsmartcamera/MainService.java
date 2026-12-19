package net.homelab.vsmartcamera;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.os.IBinder;
import android.os.SystemClock;
import android.util.AtomicFile;
import android.util.Log;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;

public final class MainService extends Service {
    static final String TAG = "VsmartCamera";
    private CameraEngine engine;
    private LiveAudio audio;
    private CameraBroker broker;

    @Override public void onCreate() {
        super.onCreate();
        NotificationManager notifications = getSystemService(NotificationManager.class);
        notifications.createNotificationChannel(new NotificationChannel("capture", "Home camera", NotificationManager.IMPORTANCE_LOW));
        Notification note = new Notification.Builder(this, "capture")
                .setSmallIcon(android.R.drawable.ic_menu_camera).setContentTitle("Home camera")
                .setContentText("Live camera • Video and room audio are saved only when recording is enabled").setOngoing(true).build();
        startForeground(1, note);
        try {
            String token = bridgeToken(createDeviceProtectedStorageContext());
            engine = new CameraEngine(this);
            audio = new LiveAudio(new HandsetAudio(this), engine::audioAllowed, SystemClock::elapsedRealtime);
            broker = new CameraBroker(command -> {
                CameraBroker.Reply result = engine.command(command);
                if ("HISTORY".equals(command) && result.status == 200 && engine.archive.recent()) {
                    audio.renewArchive(engine.archive::sound);
                }
                return result;
            }, audio, token);
            broker.start();
            Log.i(TAG, "Camera service ready");
        } catch (Exception e) {
            Log.e(TAG, "Camera service startup failed (" + e.getClass().getSimpleName() + ")");
            stopSelf();
        }
    }

    private static String bridgeToken(Context device) throws IOException {
        AtomicFile file = new AtomicFile(new File(device.getFilesDir(), "bridge.token"));
        if (file.getBaseFile().exists()) {
            String token = new String(file.readFully(), StandardCharsets.US_ASCII).trim();
            if (!token.matches("[0-9a-f]{64}")) throw new IOException("Invalid provisioned token");
            return token;
        }
        byte[] random = new byte[32];
        new SecureRandom().nextBytes(random);
        StringBuilder token = new StringBuilder(64);
        for (byte b : random) {
            token.append(Character.forDigit((b >>> 4) & 15, 16));
            token.append(Character.forDigit(b & 15, 16));
        }
        FileOutputStream output = file.startWrite();
        try {
            output.write(token.toString().getBytes(StandardCharsets.US_ASCII));
            file.finishWrite(output);
        } catch (IOException e) {
            file.failWrite(output);
            throw e;
        }
        return token.toString();
    }

    @Override public int onStartCommand(Intent intent, int flags, int startId) { return START_STICKY; }
    @Override public IBinder onBind(Intent intent) { return null; }
    @Override public void onDestroy() {
        if (broker != null) broker.close();
        if (audio != null) audio.close();
        if (engine != null) engine.shutdown();
        Log.i(TAG, "Camera service stopped");
        super.onDestroy();
    }
}
