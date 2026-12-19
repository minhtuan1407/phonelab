package net.homelab.vsmartcamera;

/** Optionally ties a frame request to the exact selection observed by this viewer. */
final class FrameRequest {
    static final long MAX_GENERATION = (1L << 53) - 1;
    private static final FrameRequest ANY = new FrameRequest(null, 0);
    private final String id;
    private final long generation;

    private FrameRequest(String id, long generation) {
        this.id = id;
        this.generation = generation;
    }

    static FrameRequest parse(String command) {
        if (command.equals("FRAME")) return ANY;
        // "FRAME " + one rear ID + space + at most 16 ASCII decimal digits.
        if (!command.startsWith("FRAME ") || command.length() < 9 || command.length() > 24 ||
                command.charAt(7) != ' ') return null;
        char id = command.charAt(6);
        if (id != '0' && id != '2' && id != '3') return null;
        long value = 0;
        for (int i = 8; i < command.length(); i++) {
            int digit = command.charAt(i) - '0';
            if (digit < 0 || digit > 9) return null;
            value = value * 10 + digit;
        }
        return value <= MAX_GENERATION ? new FrameRequest(String.valueOf(id), value) : null;
    }

    boolean matches(String selected, long currentGeneration) {
        return id == null || (id.equals(selected) && generation == currentGeneration);
    }
}
