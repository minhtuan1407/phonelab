package net.homelab.vsmartcamera;

import java.io.OutputStream;
import java.nio.ByteBuffer;
import java.util.Arrays;

/** One display-oriented, bounded NV21 image for both JPEG and inference. */
final class PreviewYuv {
    static final int MAX_JPEG_BYTES = 8 * 1024 * 1024;
    final int width;
    final int height;
    final byte[] nv21;

    private PreviewYuv(int width, int height) {
        this.width = width;
        this.height = height;
        nv21 = new byte[width * height * 3 / 2];
    }

    /** JNI encoders can swallow stream exceptions. Drop the whole frame on any overrun. */
    static final class JpegBuffer extends OutputStream {
        private byte[] bytes = new byte[32 * 1024];
        private int count;
        private boolean overflow;

        private boolean reserve(int length) {
            if (length > MAX_JPEG_BYTES - count) overflow = true;
            if (overflow) return false;
            int needed = count + length;
            if (needed > bytes.length) {
                bytes = Arrays.copyOf(bytes, Math.min(MAX_JPEG_BYTES, Math.max(needed, 2 * bytes.length)));
            }
            return true;
        }

        @Override public void write(int value) {
            if (reserve(1)) bytes[count++] = (byte) value;
        }

        @Override public void write(byte[] data, int offset, int length) {
            if (offset < 0 || length < 0 || offset > data.length - length) throw new IndexOutOfBoundsException();
            if (reserve(length)) {
                System.arraycopy(data, offset, bytes, count, length);
                count += length;
            }
        }

        void reset() { count = 0; overflow = false; }
        boolean overflowed() { return overflow; }

        byte[] frame() {
            if (overflow || count < 4 || bytes[0] != (byte) 0xff || bytes[1] != (byte) 0xd8
                    || bytes[count - 2] != (byte) 0xff || bytes[count - 1] != (byte) 0xd9) return null;
            // The broker and the next encoder invocation run on different threads.
            return Arrays.copyOf(bytes, count);
        }
    }

    static PreviewYuv read(ByteBuffer[] planes, int[] rowStrides, int[] pixelStrides,
                           int left, int top, int width, int height, int rotation, PreviewResolution resolution,
                           NightMode lighting, long time) {
        if (left < 0 || top < 0 || !PreviewResolution.withinInputBounds(width, height) ||
                (long) left + width > PreviewResolution.MAX.longEdge ||
                (long) top + height > PreviewResolution.MAX.longEdge || rotation < 0 || rotation >= 360) {
            throw new IllegalArgumentException("Invalid preview geometry");
        }
        // Crop to complete 2x2 chroma cells even if the device supplies an odd edge.
        width = (width - (left & 1)) & ~1;
        height = (height - (top & 1)) & ~1;
        left += left & 1;
        top += top & 1;
        double scale = resolution.scale(width, height);
        int outWidth = ((int) (width * scale)) & ~1;
        int outHeight = ((int) (height * scale)) & ~1;
        if (outWidth < 2 || outHeight < 2) throw new IllegalArgumentException("Empty preview crop");
        int tilt = rotation % 90;
        int quarterTurn = rotation - tilt;
        boolean sideways = quarterTurn == 90 || quarterTurn == 270;
        PreviewYuv image = new PreviewYuv(sideways ? outHeight : outWidth, sideways ? outWidth : outHeight);
        for (int plane = 0; plane < 3; plane++) {
            boolean luma = plane == 0;
            int step = luma ? 1 : 2;
            // The Image planes are Y, U, V. NV21 stores a V,U pair per 2x2 Y cell.
            int start = luma ? 0 : outWidth * outHeight + (plane == 1 ? 1 : 0);
            copy(planes[plane], rowStrides[plane], pixelStrides[plane], left / step, top / step,
                    width / step, height / step, outWidth / step, outHeight / step,
                    quarterTurn, image.nv21, start, step);
        }
        // Meter the actual scene before introducing any padding at an oblique angle.
        lighting.apply(image.nv21, image.width, image.height, time);
        if (tilt == 0) return image;
        int longLimit = resolution.longEdge, shortLimit = resolution.shortEdge;
        if (resolution == PreviewResolution.MAX || resolution == PreviewResolution.UHD || resolution == PreviewResolution.QHD) {
            // These choices can select different native streams on each lens.
            longLimit = Math.max(outWidth, outHeight);
            shortLimit = Math.min(outWidth, outHeight);
        }
        return image.tilt(tilt, longLimit, shortLimit);
    }

    private PreviewYuv tilt(int degrees, int longLimit, int shortLimit) {
        double radians = Math.toRadians(degrees);
        double cos = Math.cos(radians), sin = Math.sin(radians); // The remaining angle is 1–89°.
        double spanX = width * cos + height * sin, spanY = height * cos + width * sin;
        int limitX = spanX >= spanY ? longLimit : shortLimit;
        int limitY = spanX >= spanY ? shortLimit : longLimit;
        double fit = Math.min(1, Math.min(limitX / spanX, limitY / spanY));
        // Round the canvas outward to full NV21 chroma cells; all four source corners fit.
        int outWidth = Math.min(limitX, 2 * (int) Math.ceil(spanX * fit / 2));
        int outHeight = Math.min(limitY, 2 * (int) Math.ceil(spanY * fit / 2));
        PreviewYuv out = new PreviewYuv(outWidth, outHeight);
        sampleTilt(out, cos / fit, sin / fit, false);
        sampleTilt(out, cos / fit, sin / fit, true);
        return out;
    }

    private void sampleTilt(PreviewYuv out, double cos, double sin, boolean chroma) {
        int step = chroma ? 2 : 1;
        int w = width / step, h = height / step;
        int ow = out.width / step, oh = out.height / step;
        int start = chroma ? width * height : 0, dest = chroma ? out.width * out.height : 0;
        // Inverse-map pixel centers. Within one scanline the source coordinates only need additions.
        final int one = 1 << 16;
        int dx = (int) Math.round(cos * one), dy = (int) Math.round(-sin * one);
        double left = (1 - ow) * 0.5;
        byte black = (byte) (chroma ? 128 : 16);
        for (int y = 0; y < oh; y++) {
            double row = y + (1 - oh) * 0.5;
            int fx = (int) Math.round((w * 0.5 + left * cos + row * sin) * one);
            int fy = (int) Math.round((h * 0.5 - left * sin + row * cos) * one);
            for (int x = 0; x < ow; x++, fx += dx, fy += dy) {
                int sx = fx >> 16, sy = fy >> 16;
                if (sx >= 0 && sx < w && sy >= 0 && sy < h) {
                    int src = start + (sy * w + sx) * step;
                    out.nv21[dest++] = nv21[src];
                    if (chroma) out.nv21[dest++] = nv21[src + 1];
                } else {
                    out.nv21[dest++] = black;
                    if (chroma) out.nv21[dest++] = black;
                }
            }
        }
    }

    private static void copy(ByteBuffer source, int rowStride, int pixelStride, int left, int top,
                             int width, int height, int outWidth, int outHeight, int rotation,
                             byte[] target, int start, int step) {
        long lastColumn = ((long) left + width - 1) * pixelStride;
        long last = source.position() + ((long) top + height - 1) * rowStride + lastColumn;
        if (rowStride <= 0 || pixelStride <= 0 || lastColumn >= rowStride || last >= source.limit()) {
            throw new IllegalArgumentException("Incomplete preview plane");
        }
        int base = source.position() + top * rowStride + left * pixelStride;
        if (width == outWidth && height == outHeight && pixelStride <= 2) {
            copyNative(source.duplicate(), base, rowStride, pixelStride, width, height, rotation, target, start, step);
            return;
        }
        int[] columns = new int[outWidth];
        for (int x = 0; x < outWidth; x++) columns[x] = (x * width / outWidth) * pixelStride;

        for (int y = 0; y < outHeight; y++) {
            int row = base + (y * height / outHeight) * rowStride;
            int dest;
            int increment;
            switch (rotation) {
                case 90:  dest = outHeight - 1 - y; increment = outHeight; break;
                case 180: dest = (outHeight - y) * outWidth - 1; increment = -1; break;
                case 270: dest = (outWidth - 1) * outHeight + y; increment = -outHeight; break;
                default:  dest = y * outWidth; increment = 1;
            }
            dest = start + dest * step;
            increment *= step;
            for (int x = 0; x < outWidth; x++, dest += increment) {
                target[dest] = source.get(row + columns[x]);
            }
        }
    }

    private static void copyNative(ByteBuffer source, int base, int rowStride, int pixelStride,
                                   int width, int height, int rotation, byte[] target, int start, int step) {
        if (rotation == 0 && pixelStride == 1 && step == 1) {
            if (rowStride == width) {
                source.position(base);
                source.get(target, start, width * height);
            } else {
                for (int y = 0; y < height; y++) {
                    source.position(base + y * rowStride);
                    source.get(target, start + y * width, width);
                }
            }
            return;
        }
        boolean sideways = rotation == 90 || rotation == 270;
        // Transpose short strips into adjacent output cells. One direct-buffer get per pixel
        // or a full row of page-strided writes is especially expensive at 12 megapixels.
        int stripHeight = sideways ? Math.min(16, height) : 1;
        int rowBytes = (width - 1) * pixelStride + 1;
        byte[] strip = new byte[stripHeight * rowBytes];
        for (int y = 0; y < height; y += stripHeight) {
            int rows = Math.min(stripHeight, height - y);
            for (int row = 0; row < rows; row++) {
                source.position(base + (y + row) * rowStride);
                source.get(strip, row * rowBytes, rowBytes);
            }
            if (sideways) {
                int dest = start + (rotation == 90 ? height - 1 - y : (width - 1) * height + y) * step;
                int nextColumn = (rotation == 90 ? height : -height) * step;
                int nextRow = rotation == 90 ? -step : step;
                for (int x = 0; x < width; x++, dest += nextColumn) {
                    int src = x * pixelStride, dst = dest;
                    for (int row = 0; row < rows; row++, src += rowBytes, dst += nextRow) target[dst] = strip[src];
                }
            } else {
                int dest = start + (rotation == 0 ? y * width : (height - y) * width - 1) * step;
                int next = rotation == 0 ? step : -step;
                for (int x = 0; x < width; x++, dest += next) target[dest] = strip[x * pixelStride];
            }
        }
    }
}
