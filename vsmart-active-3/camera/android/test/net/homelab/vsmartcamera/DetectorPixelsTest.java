package net.homelab.vsmartcamera;

import java.nio.ByteBuffer;
import java.util.Arrays;

public final class DetectorPixelsTest {
    private static void check(boolean ok, String message) {
        if (!ok) throw new AssertionError(message);
    }
    public static void main(String[] args) {
        byte[] gray = {16, 16, (byte)235, (byte)235, (byte)128, (byte)128};
        ByteBuffer out = ByteBuffer.allocateDirect(12);
        DetectorPixels.rgb(gray, 2, 2, 2, 2, out);
        byte[] pixels = new byte[12];
        out.get(pixels);
        check(Arrays.equals(pixels, new byte[]{0,0,0,0,0,0,-1,-1,-1,-1,-1,-1}), "gray ramps or buffer position");
        byte[] red = {82,82,82,82,(byte)240,90};
        DetectorPixels.rgb(red, 2, 2, 1, 1, out);
        check((out.get() & 255) > 245 && (out.get() & 255) < 8 && (out.get() & 255) < 8, "NV21 stores V before U");
        try { DetectorPixels.rgb(new byte[2], 2, 2, 1, 1, out); throw new AssertionError("truncated NV21"); }
        catch (IllegalArgumentException expected) { }
        int w = 1920, h = 1080;
        byte[] hd = new byte[w * h * 3 / 2];
        Arrays.fill(hd, 0, w * h, (byte)16);
        Arrays.fill(hd, w * h, hd.length, (byte)128);
        hd[540 * w + 960] = (byte)235;
        ByteBuffer tensor = ByteBuffer.allocateDirect(300 * 300 * 3);
        DetectorPixels.rgb(hd, w, h, 300, 300, tensor);
        check(tensor.remaining() == 270000, "HD must fit the existing quantized input");
        check((tensor.get((150 * 300 + 150) * 3) & 255) == 255, "sample the middle of the HD preview");
        check(tensor.get((150 * 300 + 149) * 3) == 0, "preserve the neighboring detector input sample");
        int nativeWidth = 3000, nativeHeight = 4000;
        byte[] nativeFrame = new byte[nativeWidth * nativeHeight * 3 / 2];
        // Output (225, 60) samples (2250, 800) from the already portrait-oriented preview.
        nativeFrame[800 * nativeWidth + 2250] = 82;
        int uv = nativeWidth * nativeHeight + 400 * nativeWidth + 2250;
        nativeFrame[uv] = (byte)240;
        nativeFrame[uv + 1] = 90;
        DetectorPixels.rgb(nativeFrame, nativeWidth, nativeHeight, 300, 300, tensor);
        int sample = (60 * 300 + 225) * 3;
        check((tensor.get(sample) & 255) > 245 && (tensor.get(sample + 1) & 255) < 8
                && (tensor.get(sample + 2) & 255) < 8, "native preview coordinates and chroma order");
        try {
            DetectorPixels.rgb(red, Integer.MAX_VALUE - 1, Integer.MAX_VALUE - 1, 1, 1, out);
            throw new AssertionError("overflowing input geometry accepted");
        } catch (IllegalArgumentException expected) { }
        try {
            DetectorPixels.rgb(red, 2, 2, Integer.MAX_VALUE, Integer.MAX_VALUE, out);
            throw new AssertionError("overflowing output geometry accepted");
        } catch (IllegalArgumentException expected) { }
        System.out.println("Detector input checks passed");
    }
}
