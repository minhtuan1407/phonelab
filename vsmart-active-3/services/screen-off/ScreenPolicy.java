import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/** Remember only devices disabled by this process. Never read input events. */
final class ScreenPolicy {
    static boolean builtIn(String name) {
        return "mtk-kpd".equals(name) || "goodix_ts".equals(name) || "ff_key".equals(name);
    }

    interface Switch {
        void set(int id, boolean enabled) throws Exception;
    }

    static final class Device {
        final int id;
        final String descriptor;
        final boolean external, virtual, target, enabled;

        Device(int id, String descriptor, boolean external, boolean virtual,
                boolean target, boolean enabled) {
            this.id = id;
            this.descriptor = descriptor;
            this.external = external;
            this.virtual = virtual;
            this.target = target;
            this.enabled = enabled;
        }

        boolean eligible() {
            return id >= 0 && descriptor != null && !descriptor.isEmpty()
                    && target && !external && !virtual;
        }
    }

    private final Switch control;
    private final Map<Integer, String> disabled = new LinkedHashMap<>();

    ScreenPolicy(Switch control) { this.control = control; }

    void hold(List<Device> current) throws Exception {
        for (Device d : current) {
            if (d.eligible() && d.enabled) {
                disabled.put(d.id, d.descriptor);
                control.set(d.id, false);
            }
        }
    }

    void release(List<Device> current) throws Exception {
        Exception problem = null;
        for (Device d : current) {
            if (d.eligible() && d.descriptor.equals(disabled.get(d.id)) && !d.enabled) {
                try {
                    control.set(d.id, true);
                } catch (Exception e) {
                    problem = e;
                }
            }
        }
        if (problem != null) throw problem;
        disabled.clear();
    }
}
