import android.content.Intent;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.content.pm.Signature;
import android.hardware.usb.UsbDevice;
import android.hardware.usb.UsbManager;
import android.os.Bundle;
import android.os.IBinder;
import android.system.Os;
import android.system.OsConstants;
import java.io.FileDescriptor;
import java.io.IOException;
import java.io.RandomAccessFile;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.util.List;
import java.util.Locale;
import java.util.Scanner;
import java.util.concurrent.TimeUnit;

/** API 29 administration tool. Runs briefly on the phone when a storage interface appears. */
public final class UsbReconnect {
    static final String PACKAGE = "com.excp.podroid";
    static final Path POLICY = Paths.get("/data/adb/vsmart-usb-reconnect");
    static final Path USB = Paths.get("/sys/bus/usb/devices");
    static final Path BLOCK = Paths.get("/sys/class/block");
    static final Class<?> USB_API;
    static final Class<?> PACKAGE_API;
    static final Class<?> ACTIVITY_API;
    static {
        try {
            USB_API = Class.forName("android.hardware.usb.IUsbManager");
            PACKAGE_API = Class.forName("android.content.pm.IPackageManager");
            ACTIVITY_API = Class.forName("android.app.IActivityManager");
        } catch (ClassNotFoundException e) { throw new IllegalStateException(e); }
    }

    static Object service(String name, Class<?> api) throws Exception {
        IBinder binder = (IBinder) Class.forName("android.os.ServiceManager")
                .getMethod("getService", String.class).invoke(null, name);
        return Class.forName(api.getName() + "$Stub").getMethod("asInterface", IBinder.class).invoke(null, binder);
    }

    static String text(Path file) throws IOException {
        return new String(Files.readAllBytes(file), StandardCharsets.UTF_8).trim();
    }

    static String address(Path port) throws IOException {
        return String.format(Locale.ROOT, "/dev/bus/usb/%03d/%03d",
                Integer.parseInt(text(port.resolve("busnum"))), Integer.parseInt(text(port.resolve("devnum"))));
    }

    static UsbDevice disk(Object usb, String address, String id) throws Exception {
        Bundle attached = new Bundle();
        USB_API.getMethod("getDeviceList", Bundle.class).invoke(usb, attached);
        UsbDevice found = attached.getParcelable(address);
        if (found == null || !address.equals(found.getDeviceName()) || !id.equals(String.format(Locale.ROOT,
                "%04x:%04x", found.getVendorId(), found.getProductId()))) return null;
        if (found.getInterfaceCount() == 0) return null;
        for (int i = 0; i < found.getInterfaceCount(); i++)
            if (found.getInterface(i).getInterfaceClass() != 8) return null;
        return found;
    }

    static String command(String... cmd) throws Exception {
        Process p = new ProcessBuilder(cmd).redirectErrorStream(true).start();
        try {
            if (!p.waitFor(12, TimeUnit.SECONDS) || p.exitValue() != 0) throw new IOException(cmd[0] + " request failed");
            try (Scanner reader = new Scanner(p.getInputStream(), "UTF-8").useDelimiter("\\A")) {
                return reader.hasNext() ? reader.next() : "";
            }
        } finally { p.destroy(); }
    }

    static String volumeState(String volume) throws Exception {
        for (String line : command("/system/bin/sm", "list-volumes", "public").split("\\n")) {
            String[] fields = line.trim().split("\\s+");
            if (fields.length >= 2 && volume.equals(fields[0])) return fields[1];
        }
        return "";
    }

    static boolean mounted(String numbers, String node, String volume) throws IOException {
        for (String line : Files.readAllLines(Paths.get("/proc/1/mountinfo"), StandardCharsets.UTF_8)) {
            String[] fields = line.split(" ");
            if (fields.length > 2 && (fields[2].equals(numbers) || line.contains(" " + node + " ") ||
                    line.contains(" /dev/block/vold/" + volume + " "))) return true;
        }
        return false;
    }

    static void notifyPodroid(UsbDevice device) throws Exception {
        Intent intent = new Intent(UsbManager.ACTION_USB_DEVICE_ATTACHED).setPackage(PACKAGE)
                .addFlags(Intent.FLAG_RECEIVER_REGISTERED_ONLY).putExtra(UsbManager.EXTRA_DEVICE, device);
        Object am = service("activity", ACTIVITY_API);
        Object result = ACTIVITY_API.getMethod("broadcastIntent", Class.forName("android.app.IApplicationThread"),
                Intent.class, String.class, Class.forName("android.content.IIntentReceiver"), int.class,
                String.class, Bundle.class, String[].class, int.class, Bundle.class, boolean.class,
                boolean.class, int.class).invoke(am, null, intent, null, null, 0, null, null, null, -1,
                null, false, false, 0);
        if (((Integer) result) != 0) throw new IOException("Podroid attach notification was refused");
    }

    static void run(String mode, String portName) throws Exception {
        if (!portName.matches("[0-9]+-[0-9]+(?:\\.[0-9]+)*")) throw new IllegalArgumentException("Invalid USB port");
        Path port = USB.resolve(portName);
        String id = text(port.resolve("idVendor")) + ":" + text(port.resolve("idProduct"));
        String hash = DiskPolicy.serialHash(text(port.resolve("serial")));
        String initial = address(port);
        Object usb = service("usb", USB_API);
        UsbDevice seen = disk(usb, initial, id);
        if (seen == null) throw new IOException("Expected a current mass-storage-only enclosure");
        Object pm = service("package", PACKAGE_API);
        PackageInfo app = (PackageInfo) PACKAGE_API.getMethod("getPackageInfo", String.class, int.class, int.class)
                .invoke(pm, PACKAGE, PackageManager.GET_SIGNING_CERTIFICATES, 0);
        Signature[] signers = app.signingInfo.getApkContentsSigners();
        if (signers.length != 1) throw new IOException("Unexpected Podroid signing identity");
        String signer = DiskPolicy.digest(signers[0].toByteArray());
        if (mode.equals("identify")) {
            System.out.println(id + " " + hash + " " + signer);
            return;
        }
        if (!mode.equals("attach") || !signer.equals(text(POLICY.resolve("podroid.sha256"))))
            throw new IOException("Podroid signing identity or operation not approved");
        List<String> rules = Files.readAllLines(POLICY.resolve("drives"), StandardCharsets.US_ASCII);
        if (rules.stream().noneMatch(rule -> rule.startsWith(id + " " + hash + " "))) {
            System.out.println("disk is outside the approved list"); return;
        }
        Path part = DiskPolicy.onlyPartition(BLOCK, port);
        if (part == null) { System.out.println("waiting for a single partition"); return; }
        String partName = part.getFileName().toString();
        if (!partName.matches("sd[a-z]+[0-9]+")) throw new IOException("Unexpected partition name");
        String node = "/dev/block/" + partName;
        String numbers = text(part.resolve("dev"));
        if (!numbers.matches("[0-9]+:[0-9]+")) throw new IOException("Unexpected block device numbers");
        byte[] boot = new byte[512];
        try (RandomAccessFile block = new RandomAccessFile(node, "r")) { block.readFully(boot); }
        String uuid = DiskPolicy.ntfsUuid(boot);
        if (uuid == null || !DiskPolicy.approved(rules, id, hash, uuid)) {
            System.out.println("disk is outside the approved list"); return;
        }
        if (!command("/system/bin/content", "call", "--uri", "content://com.excp.podroid.control", "--method", "state")
                .contains("result=ok vm=running backend=qemu ")) {
            System.out.println("waiting for Podroid"); return;
        }
        String volume = "public:" + numbers.replace(':', ',');
        String state = volumeState(volume);
        if (state.equals("mounted") || state.equals("mounted_ro")) {
            if (!initial.equals(address(port)) || !part.equals(DiskPolicy.onlyPartition(BLOCK, port)) ||
                    !numbers.equals(text(part.resolve("dev")))) throw new IOException("Disk changed before Android unmount");
            try (RandomAccessFile block = new RandomAccessFile(node, "r")) { block.readFully(boot); }
            if (!uuid.equals(DiskPolicy.ntfsUuid(boot))) throw new IOException("Volume changed before Android unmount");
            command("/system/bin/sm", "unmount", volume);
            state = volumeState(volume);
        }
        if (!(state.isEmpty() || state.equals("unmounted") || state.equals("unmountable")) || mounted(numbers, node, volume)) {
            System.out.println("waiting for Android storage state " + state); return;
        }
        // The exclusive block handle also refuses a filesystem mounted in another namespace.
        FileDescriptor fd = Os.open(node, OsConstants.O_RDONLY | OsConstants.O_EXCL | OsConstants.O_CLOEXEC, 0);
        try {
            if (!OsConstants.S_ISBLK(Os.fstat(fd).st_mode) || Os.pread(fd, boot, 0, 512, 0) != 512 ||
                    !uuid.equals(DiskPolicy.ntfsUuid(boot)) || !part.equals(DiskPolicy.onlyPartition(BLOCK, port)) ||
                    !initial.equals(address(port)) || !hash.equals(DiskPolicy.serialHash(text(port.resolve("serial")))))
                throw new IOException("Attachment changed during verification");
            UsbDevice current = disk(usb, initial, id);
            if (current == null) throw new IOException("USB attachment disappeared");
            USB_API.getMethod("grantDevicePermission", UsbDevice.class, int.class).invoke(usb, current, app.applicationInfo.uid);
            notifyPodroid(current);
            System.out.println("confirmed enrolled NTFS disk and requested Podroid handoff");
            for (int i = 0; i < 16 && Files.exists(part); i++) Thread.sleep(250);
        } finally { Os.close(fd); }
    }

    public static void main(String[] args) {
        try {
            if (args.length != 2 || android.os.Process.myUid() != 0) throw new IllegalArgumentException("Requires local root, operation and USB port");
            run(args[0], args[1]);
        } catch (Exception e) {
            Throwable cause = e.getCause() == null ? e : e.getCause();
            System.err.println("USB reconnect: " + cause.getClass().getSimpleName() + ": " + cause.getMessage());
            System.exit(1);
        }
    }
}
