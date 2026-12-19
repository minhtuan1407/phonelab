package net.homelab.vsmartcamera;

import java.io.ByteArrayOutputStream;
import java.nio.ByteBuffer;
import java.util.Arrays;

/** Handler-owned RAM for one incomplete GOP and the newest complete, independently decodable GOP. */
final class VideoGop {
    private static final int MAX_UNITS = 150;
    private static final int MAX_SPAN_US = 2_000_000;
    private static final int MAX_GAP_US = 250_000;
    private static final int MAX_AGE_MS = 1500;
    private static final byte[] START = {0, 0, 0, 1};
    private byte[] sps, pps;
    private final ByteArrayOutputStream group = new ByteArrayOutputStream(128 * 1024);
    private int units;
    private long sequence;
    private long firstPts, firstAt, previousPts = -1, previousAt = -1;
    private long publishedAt = -1;
    private byte[] published;
    private double rate;

    double fps() { return rate; }
    long sequence() { return sequence; }

    byte[] newest(long after, long now) {
        long difference = (sequence - after) & 0xffffffffL;
        return published != null && now >= publishedAt && now - publishedAt < MAX_AGE_MS
                && (after == 0 || (difference != 0 && difference < 0x80000000L)) ? published : null;
    }

    private void discard() {
        group.reset();
        units = 0;
        published = null;
        rate = 0;
        publishedAt = previousPts = previousAt = -1;
    }

    void config(ByteBuffer buffer) {
        if (buffer == null) return;
        if (readNals(buffer, true) == null) {
            sps = pps = null;
            discard();
        }
    }

    void sample(ByteBuffer buffer, long pts, long now) {
        AccessUnit au = readNals(buffer, false);
        if (au == null || pts < 0) { discard(); return; }
        if (!au.picture) return;
        if (previousPts >= 0 && (pts <= previousPts || pts - previousPts > MAX_GAP_US ||
                now < previousAt || now - previousAt > 500)) discard();
        if (units != 0 && (pts - firstPts > MAX_SPAN_US || now - firstAt > 2000)) discard();
        previousPts = pts;
        previousAt = now;
        if (au.idr) {
            if (units != 0) {
                long duration = now - firstAt;
                sequence = (sequence + 1) & 0xffffffffL;
                if (sequence == 0) sequence = 1;
                published = group.toByteArray();
                ByteBuffer.wrap(published).putInt((int) sequence);
                publishedAt = now;
                if (duration > 0) {
                    double observed = 1000.0 * units / duration;
                    rate = rate == 0 ? observed : 0.7 * rate + 0.3 * observed;
                }
            }
            units = 0;
            if (sps == null || pps == null) return;
            group.reset();
            putInt(group, 0); // Sequence is assigned on completion.
            firstPts = pts;
            firstAt = now;
        } else if (units == 0) return;

        int length = au.data.size() + (au.idr ? sps.length + pps.length : 0);
        if (units == MAX_UNITS || length > CameraBroker.MAX_VIDEO - group.size() - 8) { discard(); return; }
        putInt(group, length);
        putInt(group, (int) (pts - firstPts));
        if (au.idr) {
            group.write(sps, 0, sps.length);
            group.write(pps, 0, pps.length);
        }
        try { au.data.writeTo(group); } catch (java.io.IOException impossible) { throw new AssertionError(impossible); }
        units++;
    }

    private static void putInt(ByteArrayOutputStream dest, int value) {
        dest.write(value >>> 24);
        dest.write(value >>> 16);
        dest.write(value >>> 8);
        dest.write(value);
    }

    private static final class AccessUnit {
        final ByteArrayOutputStream data;
        boolean picture, idr;
        AccessUnit(int length) { data = new ByteArrayOutputStream(length); }
    }

    private static int startLength(byte[] data, int at) {
        if (at + 3 > data.length || data[at] != 0 || data[at + 1] != 0) return 0;
        if (data[at + 2] == 1) return 3;
        return data[at + 2] == 0 && at + 4 <= data.length && data[at + 3] == 1 ? 4 : 0;
    }

    private static boolean lengthPrefixed(byte[] data) {
        ByteBuffer fields = ByteBuffer.wrap(data);
        while (fields.hasRemaining()) {
            if (fields.remaining() < 5) return false;
            int size = fields.getInt();
            if (size <= 0 || size > fields.remaining()) return false;
            int header = fields.get(fields.position()) & 255;
            if (header >= 128 || (header & 31) == 0 || (header & 31) > 23) return false;
            fields.position(fields.position() + size);
        }
        return true;
    }

    // Android CSD is Annex B. Also accept AVC samples with four-byte NAL lengths.
    private AccessUnit readNals(ByteBuffer input, boolean configuration) {
        if (input == null || input.remaining() < 4 || input.remaining() > CameraBroker.MAX_VIDEO) return null;
        byte[] raw = new byte[input.remaining()];
        input.duplicate().get(raw);
        AccessUnit au = new AccessUnit(configuration ? 0 : raw.length);
        int prefixSize = startLength(raw, 0);
        boolean annexB = prefixSize == 4 || (prefixSize == 3 && !lengthPrefixed(raw));
        for (int at = 0; at < raw.length;) {
            int begin, end;
            if (annexB) {
                int prefix = startLength(raw, at);
                if (prefix == 0) return null;
                begin = at + prefix;
                end = begin;
                while (end < raw.length && startLength(raw, end) == 0) end++;
            } else {
                if (raw.length - at < 4) return null;
                int length = ByteBuffer.wrap(raw, at, 4).getInt();
                begin = at + 4;
                if (length <= 0 || length > raw.length - begin) return null;
                end = begin + length;
            }
            if (end <= begin || (raw[begin] & 0x80) != 0) return null;
            int type = raw[begin] & 31;
            if (type == 0 || type > 23) return null;
            if (type == 7 || type == 8) {
                if (end - begin > 16 * 1024) return null;
                byte[] parameter = new byte[4 + end - begin];
                parameter[3] = 1;
                System.arraycopy(raw, begin, parameter, 4, end - begin);
                byte[] old = type == 7 ? sps : pps;
                if (old != null && !Arrays.equals(parameter, old)) discard();
                if (type == 7) sps = parameter; else pps = parameter;
            } else if (!configuration) {
                au.data.write(START, 0, 4);
                au.data.write(raw, begin, end - begin);
                if (type >= 1 && type <= 5) au.picture = true;
                if (type == 5) au.idr = true;
            }
            at = end;
        }
        return au;
    }
}
