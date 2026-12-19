import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Arrays;
import java.util.Collections;

public class DiskPolicyTest {
    public static void main(String[] args) throws Exception {
        String hash = DiskPolicy.serialHash("example enclosure");
        String uuid = "123456789ABCDEF0";
        String rule = "2109:0715 " + hash + " " + uuid;
        assert DiskPolicy.approved(Collections.singletonList(rule), "2109:0715", hash, uuid);
        assert !DiskPolicy.approved(Collections.singletonList(rule), "2109:0715", hash, "003456789ABCDEF0");
        assert !DiskPolicy.approved(Collections.singletonList(rule), "2109:0715", DiskPolicy.serialHash("other"), uuid);
        assert !DiskPolicy.approved(Collections.singletonList(rule), "ffff:0715", hash, uuid);
        assert !DiskPolicy.approved(Arrays.asList(rule, "malformed"), "2109:0715", hash, uuid);
        byte[] boot = new byte[512];
        System.arraycopy("NTFS    ".getBytes("US-ASCII"), 0, boot, 3, 8);
        boot[510] = 0x55; boot[511] = (byte) 0xaa;
        for (int n = 0; n < 8; n++) boot[72 + n] = (byte)(0x123456789abcdef0L >>> (n * 8));
        assert uuid.equals(DiskPolicy.ntfsUuid(boot));
        boot[3] = 0;
        assert DiskPolicy.ntfsUuid(boot) == null;
        assert DiskPolicy.ntfsUuid(new byte[64]) == null;
        Path temp = Files.createTempDirectory("usb-reconnect-policy");
        try {
            Path usb = Files.createDirectories(temp.resolve("usb1/1-2"));
            Path other = Files.createDirectories(temp.resolve("usb1/1-2.3/sdb/sdb1"));
            Path disk = Files.createDirectories(usb.resolve("host/block/sda"));
            Path part = Files.createDirectory(disk.resolve("sda1"));
            Path index = Files.createDirectory(temp.resolve("index"));
            Files.write(part.resolve("partition"), new byte[]{49});
            Files.createSymbolicLink(index.resolve("sda"), disk);
            Files.createSymbolicLink(index.resolve("sda1"), part);
            Files.createSymbolicLink(index.resolve("sdb1"), other);
            assert DiskPolicy.onlyPartition(index, usb).equals(index.resolve("sda1"));
            Path second = Files.createDirectory(disk.resolve("sda2"));
            Files.write(second.resolve("partition"), new byte[]{50});
            Files.createSymbolicLink(index.resolve("sda2"), second);
            assert DiskPolicy.onlyPartition(index, usb) == null;
        } finally {
            try (java.util.stream.Stream<Path> paths = Files.walk(temp)) {
                for (Path p : (Iterable<Path>) paths.sorted(java.util.Comparator.reverseOrder())::iterator)
                    Files.delete(p);
            }
        }
        System.out.println("Verified enclosure, NTFS identity and single-partition matching.");
    }
}
