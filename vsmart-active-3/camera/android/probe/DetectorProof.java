package net.homelab.vsmartcamera.check;

import android.app.Activity;
import android.app.Instrumentation;
import android.graphics.Bitmap;
import android.hardware.camera2.CameraCharacteristics;
import android.hardware.camera2.CameraManager;
import android.graphics.BitmapFactory;
import android.os.Bundle;
import android.os.SystemClock;
import java.io.InputStream;
import java.util.Arrays;
import net.homelab.vsmartcamera.PersonDetector;
import org.json.JSONArray;

/** Separate test APK. It never opens a camera or reads personal photos. */
public final class DetectorProof extends Instrumentation {
    @Override public void onCreate(Bundle args) { super.onCreate(args); start(); }
    @Override public void onStart() {
        Bundle result = new Bundle();
        int code = Activity.RESULT_CANCELED;
        try (java.io.BufferedReader reader = new java.io.BufferedReader(new java.io.FileReader("/sys/class/power_supply/battery/temp"))) {
            result.putString("battery_node", reader.readLine());
        } catch (Exception ignored) { result.putString("battery_node", "unavailable"); }
        CameraManager cameras = getTargetContext().getSystemService(CameraManager.class);
        try {
            result.putString("listed_cameras", Arrays.toString(cameras.getCameraIdList()));
            for (String id : new String[]{"0", "2", "3"}) {
                try {
                    CameraCharacteristics c = cameras.getCameraCharacteristics(id);
                    result.putString("lens_" + id, "facing=" + c.get(CameraCharacteristics.LENS_FACING)
                            + " physicalIds=" + c.getPhysicalCameraIds());
                } catch (Exception e) {
                    result.putString("lens_" + id, e.getClass().getSimpleName() + ": " + e.getMessage());
                }
            }
        } catch (Exception e) { result.putString("catalog_error", e.getClass().getSimpleName()); }
        try (InputStream source = getContext().getAssets().open("portrait.jpg");
             PersonDetector detector = new PersonDetector(getTargetContext())) {
            Bitmap image = Bitmap.createScaledBitmap(BitmapFactory.decodeStream(source), 320, 240, true);
            byte[] frame = nv21(image);
            long start = SystemClock.elapsedRealtime();
            JSONArray positives = detector.detect(frame, 320, 240, 0);
            result.putLong("positive_ms", SystemClock.elapsedRealtime() - start);
            int people = positives.length();
            Arrays.fill(frame, (byte)128);
            int empty = detector.detect(frame, 320, 240, 0).length();
            result.putInt("known_people", people);
            result.putInt("empty_scene", empty);
            if (people >= 1 && empty == 0) code = Activity.RESULT_OK;
        } catch (Exception | LinkageError e) {
            result.putString("error", e.getClass().getSimpleName() + ": " + e.getMessage());
        }
        finish(code, result);
    }

    private static byte[] nv21(Bitmap image) {
        int w = image.getWidth(), h = image.getHeight();
        int[] rgb = new int[w * h];
        image.getPixels(rgb, 0, w, 0, 0, w, h);
        byte[] data = new byte[w * h * 3 / 2];
        for (int y = 0; y < h; y++) for (int x = 0; x < w; x++) {
            int color = rgb[y * w + x];
            int r = color >> 16 & 255, g = color >> 8 & 255, b = color & 255;
            data[y * w + x] = (byte)(16 + ((66*r + 129*g + 25*b + 128) >> 8));
            if ((x & 1) == 0 && (y & 1) == 0) {
                int i = w*h + (y/2)*w + x;
                data[i] = (byte)(128 + ((112*r - 94*g - 18*b + 128) >> 8));
                data[i+1] = (byte)(128 + ((-38*r - 74*g + 112*b + 128) >> 8));
            }
        }
        return data;
    }
}
