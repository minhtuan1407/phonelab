package net.homelab.vsmartcamera;

/** Camera2 crop coordinates start at (0, 0) in the active sensor array. */
final class SensorZoom {
    final int maximum;
    private final int width, height;

    SensorZoom(int width, int height, Float limit) {
        this.width = width;
        this.height = height;
        int supported = limit != null && Float.isFinite(limit) ? limit.intValue() : 1;
        maximum = Math.max(1, Math.min(Math.min(4, supported), Math.min(width, height)));
    }

    int effective(int desired) { return Math.max(1, Math.min(maximum, desired)); }

    int[] crop(int desired) {
        if (width <= 0 || height <= 0) return null;
        int zoom = effective(desired);
        int w = width / zoom, h = height / zoom;
        int left = (width - w) / 2, top = (height - h) / 2;
        return new int[]{left, top, left + w, top + h};
    }

    Double measured(int left, int top, int right, int bottom) {
        if (left < 0 || top < 0 || right > width || bottom > height || right <= left || bottom <= top) return null;
        // A 16:9 output may receive an additional crop in one dimension of a 4:3 sensor.
        return Math.min((double) width / (right - left), (double) height / (bottom - top));
    }
}
