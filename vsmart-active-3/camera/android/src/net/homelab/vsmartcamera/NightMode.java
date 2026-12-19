package net.homelab.vsmartcamera;

/** Measures the original Y plane. The lookup table preserves black, white and chroma. */
final class NightMode {
    private static final int DARK = 55;
    private static final int BRIGHT = 100;
    private static final int HOLD_MS = 2000;
    private static final byte[] LIFT = new byte[256];

    static {
        for (int y = 0; y < LIFT.length; y++) {
            int signal = Math.max(0, Math.min(219, y - 16));
            int gain = (signal * (219 - signal)) / 548;
            LIFT[y] = (byte) (y + gain);
        }
    }

    private String selected = "auto";
    private boolean measured;
    private boolean darkScene;
    private long changeSince = -1;

    String mode() { return selected; }
    boolean active() { return selected.equals("night") || (selected.equals("auto") && darkScene); }
    boolean requiresJpeg(boolean currentViewerSample) {
        return selected.equals("night") || (currentViewerSample && active());
    }

    void select(String mode) { selected = mode; }

    void resetScene() {
        measured = false;
        darkScene = false;
        changeSince = -1;
    }

    static int compensation(float evPerStep, int upperSteps) {
        if (!(evPerStep > 0 && evPerStep <= 1) || upperSteps < 1) return 0;
        return Math.min(upperSteps, Math.max(1, Math.round(0.5f / evPerStep)));
    }

    void apply(byte[] nv21, int width, int height, long time) {
        int samples = 0, total = 0;
        int dy = Math.max(1, height / 24), dx = Math.max(1, width / 32);
        for (int y = dy / 2; y < height; y += dy) {
            for (int x = dx / 2; x < width; x += dx) {
                total += nv21[y * width + x] & 255;
                samples++;
            }
        }
        int mean = total / samples;
        if (!measured) {
            measured = true;
            darkScene = mean <= DARK;
        } else if ((darkScene && mean >= BRIGHT) || (!darkScene && mean <= DARK)) {
            if (changeSince < 0) changeSince = time;
            if (time - changeSince >= HOLD_MS) {
                darkScene = !darkScene;
                changeSince = -1;
            }
        } else {
            changeSince = -1;
        }
        if (active() && mean > 20) {
            for (int i = 0; i < width * height; i++) nv21[i] = LIFT[nv21[i] & 255];
        }
    }
}
