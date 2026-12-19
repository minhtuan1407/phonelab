import android.os.Build;
import android.os.IBinder;
import android.os.Process;
import android.os.SystemClock;
import android.view.InputDevice;
import java.io.File;
import java.lang.reflect.Method;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.List;
import java.util.Set;

/** Android 10 only. Uses the framework input switches, never the event stream. */
public final class ScreenOff {
    private static final File ENABLED = new File("/data/vsmart-native/config/screen-off/enabled");
    private static final File PAUSED = new File("/data/vsmart-native/config/screen-off/paused");
    private static final int NO_DOZE = 1;
    private static final int APPLICATION = 0;
    private final Class<?> inputApi = Class.forName("android.hardware.input.IInputManager");
    private final Class<?> powerApi = Class.forName("android.os.IPowerManager");
    private final Object input = service("input", inputApi);
    private final Object power = service("power", powerApi);
    private final Method interactive = powerApi.getMethod("isInteractive");
    private final Method sleep = powerApi.getMethod("goToSleep", long.class, int.class, int.class);
    private final Method enabled = inputApi.getMethod("isInputDeviceEnabled", int.class);
    private final Method lookup = inputApi.getMethod("getInputDevice", int.class);
    private final Method ids = inputApi.getMethod("getInputDeviceIds");
    private final Method turnOn = inputApi.getMethod("enableInputDevice", int.class);
    private final Method turnOff = inputApi.getMethod("disableInputDevice", int.class);
    private final ScreenPolicy policy = new ScreenPolicy(this::set);

    private ScreenOff() throws Exception {}

    private static Object service(String name, Class<?> api) throws Exception {
        IBinder binder = (IBinder) Class.forName("android.os.ServiceManager")
                .getMethod("getService", String.class).invoke(null, name);
        if (binder == null) throw new IllegalStateException("Service unavailable");
        return Class.forName(api.getName() + "$Stub").getMethod("asInterface", IBinder.class)
                .invoke(null, binder);
    }

    private boolean awake() throws Exception {
        return (Boolean) interactive.invoke(power);
    }

    private List<ScreenPolicy.Device> snapshot(boolean report) throws Exception {
        List<ScreenPolicy.Device> devices = new ArrayList<>();
        Set<String> names = new HashSet<>();
        for (int id : (int[]) ids.invoke(input)) {
            InputDevice d = (InputDevice) lookup.invoke(input, id);
            if (d == null || id < 0 || d.isVirtual() || d.isExternal()
                    || !ScreenPolicy.builtIn(d.getName())) continue;
            if (!names.add(d.getName())) throw new IllegalStateException("Ambiguous built-in input");
            boolean on = (Boolean) enabled.invoke(input, id);
            devices.add(new ScreenPolicy.Device(id, d.getDescriptor(), false, false, true, on));
            if (report) System.out.println(d.getName() + " enabled=" + on);
        }
        if (report) System.out.println("interactive=" + awake() + " targets=" + devices.size());
        return devices;
    }

    private void set(int id, boolean on) throws Exception {
        (on ? turnOn : turnOff).invoke(input, id);
        for (int i = 0; i < 20; i++) {
            if ((Boolean) enabled.invoke(input, id) == on) return;
            SystemClock.sleep(50);
        }
        throw new IllegalStateException("Input switch failed");
    }

    private void guard(boolean trial) throws Exception {
        long end = trial ? SystemClock.elapsedRealtime() + 60000 : Long.MAX_VALUE;
        long nextCheck = 0;
        try {
            while (SystemClock.elapsedRealtime() < end && (trial || (ENABLED.isFile() && !PAUSED.isFile()))) {
                long now = SystemClock.elapsedRealtime();
                if (now >= nextCheck) {
                    List<ScreenPolicy.Device> inputs = snapshot(false);
                    if (inputs.size() != 3) throw new IllegalStateException("Unexpected input set");
                    policy.hold(inputs);
                    nextCheck = now + 15000;
                }
                if (awake()) sleep.invoke(power, SystemClock.uptimeMillis(), APPLICATION, NO_DOZE);
                SystemClock.sleep(750);
            }
        } finally {
            policy.release(snapshot(false));
        }
    }

    public static void main(String[] args) {
        try {
            if (args.length != 1 || Process.myUid() != 0 || !Build.DEVICE.equals("coconut")
                    || Build.VERSION.SDK_INT != 29) throw new IllegalArgumentException();
            ScreenOff job = new ScreenOff();
            if (args[0].equals("status")) job.snapshot(true);
            else if (args[0].equals("trial")) job.guard(true);
            else if (args[0].equals("watch")) job.guard(false);
            else throw new IllegalArgumentException();
        } catch (Exception e) {
            System.err.println("Screen control failed (" + e.getClass().getSimpleName() + ")");
            System.exit(1);
        }
    }
}
