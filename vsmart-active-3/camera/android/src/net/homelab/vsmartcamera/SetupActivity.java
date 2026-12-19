package net.homelab.vsmartcamera;

import android.Manifest;
import android.app.Activity;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.os.Bundle;
import android.widget.Toast;

public final class SetupActivity extends Activity {
    @Override public void onCreate(Bundle state) {
        super.onCreate(state);
        if (granted(Manifest.permission.CAMERA) && granted(Manifest.permission.RECORD_AUDIO)) startCameraService();
        else requestPermissions(new String[]{Manifest.permission.CAMERA, Manifest.permission.RECORD_AUDIO}, 1);
    }
    private boolean granted(String permission) {
        return checkSelfPermission(permission) == PackageManager.PERMISSION_GRANTED;
    }
    @Override public void onRequestPermissionsResult(int code, String[] names, int[] grants) {
        super.onRequestPermissionsResult(code, names, grants);
        if (code != 1) return;
        if (granted(Manifest.permission.CAMERA)) {
            if (!granted(Manifest.permission.RECORD_AUDIO)) {
                Toast.makeText(this, "Allow microphone access to hear the phone in Live view.", Toast.LENGTH_LONG).show();
            }
            startCameraService();
        } else {
            Toast.makeText(this, "Camera permission is needed for the live view.", Toast.LENGTH_LONG).show();
            finish();
        }
    }
    private void startCameraService() {
        startForegroundService(new Intent(this, MainService.class));
        finish();
    }
}
