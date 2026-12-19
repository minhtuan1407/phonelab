package net.homelab.vsmartcamera;

import java.util.regex.Matcher;
import java.util.regex.Pattern;

/** Generation protects camera settings. The unsigned cursor identifies a complete GOP. */
final class VideoRequest {
    private static final Pattern COMMAND = Pattern.compile("VIDEO (0|[1-9][0-9]{0,15}) (0|[1-9][0-9]{0,9})");
    final long generation, after;

    private VideoRequest(long generation, long after) {
        this.generation = generation;
        this.after = after;
    }

    static VideoRequest parse(String command) {
        Matcher fields = COMMAND.matcher(command);
        if (!fields.matches()) return null;
        long generation = Long.parseLong(fields.group(1));
        long after = Long.parseLong(fields.group(2));
        return generation <= FrameRequest.MAX_GENERATION && after <= 0xffffffffL
                ? new VideoRequest(generation, after) : null;
    }
}
