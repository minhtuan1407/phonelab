import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.DirectoryStream;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.List;
import java.util.Locale;

final class DiskPolicy {
    static String hex(byte[] value) {
        StringBuilder out = new StringBuilder(value.length * 2);
        for (byte b : value) out.append(String.format(Locale.ROOT, "%02x", b & 255));
        return out.toString();
    }

    static String digest(byte[] data) {
        try {
            return hex(MessageDigest.getInstance("SHA-256").digest(data));
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    static String serialHash(String serial) {
        if (serial.isEmpty()) throw new IllegalArgumentException("USB enclosure has no serial");
        return digest(serial.getBytes(StandardCharsets.UTF_8));
    }

    static boolean approved(List<String> rules, String id, String serial, String uuid) {
        String expected = id + " " + serial + " " + uuid;
        boolean found = false;
        for (String rule : rules) {
            if (!rule.matches("[0-9a-f]{4}:[0-9a-f]{4} [0-9a-f]{64} [0-9A-F]{16}")) return false;
            if (rule.equals(expected)) found = true;
        }
        return found;
    }

    static String ntfsUuid(byte[] boot) {
        if (boot.length != 512 || boot[510] != 0x55 || boot[511] != (byte) 0xaa ||
                !"NTFS    ".equals(new String(boot, 3, 8, StandardCharsets.US_ASCII))) return null;
        byte[] serial = new byte[8];
        for (int i = 0; i < 8; i++) serial[i] = boot[79 - i];
        return hex(serial).toUpperCase(Locale.ROOT);
    }

    static Path onlyPartition(Path index, Path usb) throws IOException {
        Path device = usb.toRealPath();
        Path only = null;
        int disks = 0;
        try (DirectoryStream<Path> nodes = Files.newDirectoryStream(index, "sd*")) {
            for (Path node : nodes) {
                if (!node.toRealPath().startsWith(device)) continue;
                if (!Files.exists(node.resolve("partition"))) {
                    disks++;
                } else {
                    if (only != null) return null;
                    only = node;
                }
            }
        }
        return disks == 1 ? only : null;
    }
}
