package net.homelab.vsmartcamera;

/** JPEG canvas bounds and the actual YUV stream used for each supported viewing resolution. */
enum PreviewResolution {
    STANDARD(640, 480), HD(1280, 720), FULL_HD(1920, 1080), QHD(2560, 1440), UHD(3840, 2160),
    MAX(4096, 3072, "max");

    final int longEdge, shortEdge;
    final String token;

    PreviewResolution(int longEdge, int shortEdge) {
        this(longEdge, shortEdge, Integer.toString(shortEdge));
    }

    PreviewResolution(int longEdge, int shortEdge, String token) {
        this.longEdge = longEdge;
        this.shortEdge = shortEdge;
        this.token = token;
    }

    static boolean withinInputBounds(int width, int height) {
        return width >= 2 && height >= 2 && Math.max(width, height) <= MAX.longEdge
                && Math.min(width, height) <= MAX.shortEdge;
    }

    double scale(int width, int height) {
        return Math.min(1, Math.min((double) longEdge / Math.max(width, height),
                (double) shortEdge / Math.min(width, height)));
    }

    static PreviewResolution parse(String token) {
        for (PreviewResolution option : values()) {
            if (option.token.equals(token)) return option;
        }
        return null;
    }

    static final class Stream {
        final int width, height;
        final PreviewResolution resolution;

        Stream(int width, int height, PreviewResolution resolution) {
            this.width = width;
            this.height = height;
            this.resolution = resolution;
        }

        int shortEdge() { return Math.min(width, height); }
        int previewShortEdge() { return (int) (shortEdge() * resolution.scale(width, height)) & ~1; }
    }

    static final class Catalog {
        private final Stream[] streams = new Stream[values().length];
        private final int sensorLong, sensorShort;
        private long closest = Long.MAX_VALUE;
        private int nativeDetail;

        Catalog() { this(0, 0); }

        Catalog(int sensorWidth, int sensorHeight) {
            sensorLong = Math.max(sensorWidth, sensorHeight);
            sensorShort = Math.min(sensorWidth, sensorHeight);
        }

        void add(int width, int height) {
            if (!withinInputBounds(width, height) || ((width | height) & 1) != 0) return;
            int longer = Math.max(width, height), shorter = Math.min(width, height);
            int pixels = width * height;
            // Larger padded HAL buffers can describe the same pixels as an exact active-array match.
            int detail = sensorShort > 0 ? Math.min(longer, sensorLong) * Math.min(shorter, sensorShort) : pixels;
            Stream nativeStream = streams[MAX.ordinal()];
            if (nativeStream == null || detail > nativeDetail ||
                    (detail == nativeDetail && pixels < nativeStream.width * nativeStream.height)) {
                nativeDetail = detail;
                streams[MAX.ordinal()] = new Stream(width, height, MAX);
            }
            // Keep the original nearest-input and allocation budget for background/480 capture.
            long dx = longer - STANDARD.longEdge, dy = shorter - STANDARD.shortEdge;
            long distance = dx * dx + dy * dy;
            if (pixels <= 8_000_000 && distance < closest) {
                closest = distance;
                streams[STANDARD.ordinal()] = new Stream(width, height, STANDARD);
            }
            if (longer * 9 != shorter * 16 || shorter > UHD.shortEdge) return;
            PreviewResolution tier = shorter <= HD.shortEdge ? HD : shorter <= FULL_HD.shortEdge ? FULL_HD
                    : shorter <= QHD.shortEdge ? QHD : UHD;
            Stream wide = new Stream(width, height, tier);
            if (shorter == HD.shortEdge || shorter == FULL_HD.shortEdge) streams[tier.ordinal()] = wide;
            if (shorter <= QHD.shortEdge) keepWidest(QHD, wide);
            keepWidest(UHD, wide);
        }

        private void keepWidest(PreviewResolution option, Stream wide) {
            Stream current = streams[option.ordinal()];
            if (current == null || wide.shortEdge() > current.shortEdge()) streams[option.ordinal()] = wide;
        }

        boolean supports(PreviewResolution option) {
            Stream stream = streams[option.ordinal()];
            if (stream == null) return false;
            if (option == QHD) return stream.shortEdge() > FULL_HD.shortEdge;
            if (option == UHD) return stream.shortEdge() > QHD.shortEdge;
            return true;
        }

        Stream select(PreviewResolution maximum) {
            for (int i = maximum.ordinal(); i >= 0; i--) {
                if (streams[i] != null) return streams[i];
            }
            return null;
        }
    }
}
