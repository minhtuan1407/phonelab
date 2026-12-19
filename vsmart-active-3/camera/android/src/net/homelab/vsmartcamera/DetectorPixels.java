package net.homelab.vsmartcamera;

import java.nio.ByteBuffer;

/** Sample an upright NV21 preview into SSD MobileNet's quantized RGB input. */
final class DetectorPixels {
    private DetectorPixels() {}

    static void rgb(byte[] frame, int width, int height, int outWidth, int outHeight, ByteBuffer out) {
        if (width <= 0 || height <= 0 || (width & 1) != 0 || (height & 1) != 0 ||
                outWidth <= 0 || outHeight <= 0 || (long) width * height > frame.length * 2L / 3 ||
                (long) outWidth * outHeight > out.capacity() / 3) {
            throw new IllegalArgumentException("Invalid preview geometry");
        }
        int uvStart = width * height;
        out.clear();
        for (int y = 0; y < outHeight; y++) {
            int row = (int) ((long) y * height / outHeight);
            int yStart = row * width, uvRow = uvStart + (row / 2) * width;
            for (int x = 0; x < outWidth; x++) {
                int col = (int) ((long) x * width / outWidth);
                int luma = 298 * Math.max(0, (frame[yStart + col] & 255) - 16);
                int uv = uvRow + (col & ~1);
                int v = (frame[uv] & 255) - 128;
                int u = (frame[uv + 1] & 255) - 128;
                out.put(channel(luma + 409 * v));
                out.put(channel(luma - 100 * u - 208 * v));
                out.put(channel(luma + 516 * u));
            }
        }
        out.flip();
    }

    private static byte channel(int value) {
        return (byte) Math.min(255, Math.max(0, (value + 128) >> 8));
    }
}
