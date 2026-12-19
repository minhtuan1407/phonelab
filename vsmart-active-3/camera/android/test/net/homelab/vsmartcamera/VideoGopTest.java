package net.homelab.vsmartcamera;

import java.nio.ByteBuffer;
import java.util.Arrays;

public final class VideoGopTest {
    private static final byte[] SPS = {0,0,0,1,0x67,0x42,0,0x20};
    private static final byte[] PPS = {0,0,0,1,0x68,1};
    private static final byte[] IDR = {0,0,0,1,0x65,2};
    private static final byte[] DELTA = {0,0,1,0x41,3};

    private static void check(boolean value, String message) {
        if (!value) throw new AssertionError(message);
    }

    private static void sample(VideoGop gop, byte[] bytes, long pts, long time) {
        gop.sample(ByteBuffer.wrap(bytes), pts, time);
    }

    private static void config(VideoGop gop) {
        gop.config(ByteBuffer.wrap(SPS));
        gop.config(ByteBuffer.wrap(PPS));
    }

    private static void independent() {
        VideoGop gop = new VideoGop();
        sample(gop, IDR, 0, 0);  // The decoder would have no parameter sets.
        config(gop);
        sample(gop, DELTA, 50000, 50);
        sample(gop, IDR, 100000, 100);
        check(gop.newest(0, 100) == null, "partial GOP exposed");
        sample(gop, DELTA, 150000, 150);
        sample(gop, IDR, 200000, 200);
        byte[] bytes = gop.newest(0, 200);
        check(bytes != null, "independent GOP unavailable");
        ByteBuffer body = ByteBuffer.wrap(bytes);
        check(body.getInt() == 1, "first sequence");
        int count = body.getInt();
        check(body.getInt() == 0, "first timestamp");
        byte[] key = new byte[count];
        body.get(key);
        byte[] expected = {0,0,0,1,0x67,0x42,0,0x20,0,0,0,1,0x68,1,0,0,0,1,0x65,2};
        check(Arrays.equals(expected, key), "SPS/PPS or IDR missing");
        check(body.getInt() == 6 && body.getInt() == 50000, "delta size or relative timestamp");
        byte[] delta = new byte[6];
        body.get(delta);
        check(Arrays.equals(new byte[]{0,0,0,1,0x41,3}, delta) && !body.hasRemaining(), "Annex B delta");
        check(gop.newest(1, 201) == null && gop.newest(2, 201) == null, "stale/replayed cursor");
        check(gop.newest(0, 3000) == null, "stale media");
        sample(gop, DELTA, 250000, 250);
        sample(gop, IDR, 300000, 300);
        check(ByteBuffer.wrap(gop.newest(1, 301)).getInt() == 2, "successor not published");
        check(gop.fps() == 20, "measured cadence");
    }

    private static void discontinuities() {
        VideoGop gop = new VideoGop();
        config(gop);
        sample(gop, IDR, 0, 0);
        sample(gop, DELTA, 40000, 40);
        sample(gop, DELTA, 30000, 50);
        sample(gop, IDR, 60000, 60);
        check(gop.newest(0, 60) == null, "backwards timestamps published");
        sample(gop, IDR, 900000, 900);
        check(gop.newest(0, 900) == null, "long capture gap published");
        sample(gop, DELTA, 950000, 950);
        sample(gop, IDR, 1000000, 1000);
        check(gop.newest(0, 1000) != null, "restart after gap");
        byte[] large = new byte[CameraBroker.MAX_VIDEO];
        large[3] = 1;
        large[4] = 0x41;
        sample(gop, large, 1050000, 1050);
        sample(gop, IDR, 1100000, 1100);
        check(gop.newest(0, 1100) == null, "oversized group or old data exposed");
        for (int i = 1; i <= 151; i++) sample(gop, DELTA, 1100000 + 5000 * i, 1100 + 5 * i);
        sample(gop, IDR, 1900000, 1900);
        check(gop.newest(0, 1900) == null, "excess unit count");
    }

    private static void lengthPrefixedIdr() {
        VideoGop gop = new VideoGop();
        config(gop);
        // A valid 321-byte AVCC NAL length starts with the same three bytes as a short Annex-B prefix.
        byte[] lengthPrefixed = new byte[325];
        ByteBuffer.wrap(lengthPrefixed).putInt(321).put((byte) 0x65);
        Arrays.fill(lengthPrefixed, 5, lengthPrefixed.length, (byte) 37);
        sample(gop, lengthPrefixed, 0, 0);
        sample(gop, IDR, 50000, 50);
        byte[] frame = gop.newest(0, 50);
        check(frame != null, "length-prefixed IDR mistaken for a delta");
        ByteBuffer body = ByteBuffer.wrap(frame);
        check(body.getInt(4) == SPS.length + PPS.length + 325, "length-prefixed NAL length");
        check(body.getInt(12 + SPS.length + PPS.length) == 1, "AVCC start code");
    }

    public static void main(String[] args) {
        independent();
        discontinuities();
        lengthPrefixedIdr();
        System.out.println("AVC GOP framing, continuity, bounds, freshness and cursors passed.");
    }
}
