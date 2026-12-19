import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;

/** Test the policy without a device or the Android framework. */
public final class ScreenPolicyTest {
    private static ScreenPolicy.Device input(int id, String key, boolean on) {
        return new ScreenPolicy.Device(id, key, false, false, true, on);
    }

    public static void main(String[] ignored) throws Exception {
        for (String name : Arrays.asList("mtk-kpd", "goodix_ts", "ff_key")) {
            assert ScreenPolicy.builtIn(name);
        }
        for (String name : Arrays.asList("Virtual", "ACCDET", "m1120_up", "mtk-kpd2", "")) {
            assert !ScreenPolicy.builtIn(name);
        }
        List<String> ops = new ArrayList<>();
        ScreenPolicy p = new ScreenPolicy((id, on) -> ops.add(id + ":" + on));
        List<ScreenPolicy.Device> original = Arrays.asList(
                input(3, "buttons", true), input(4, "touch", true),
                input(5, "previously off", false),
                new ScreenPolicy.Device(6, "usb", true, false, true, true),
                new ScreenPolicy.Device(-1, "virtual", false, true, true, true),
                new ScreenPolicy.Device(7, "sensor", false, false, false, true));
        p.hold(original);
        assert ops.equals(Arrays.asList("3:false", "4:false"));
        ops.clear();
        List<ScreenPolicy.Device> held = Arrays.asList(input(3, "buttons", false),
                input(4, "touch", false), input(5, "previously off", false));
        p.hold(held);
        assert ops.isEmpty();
        p.release(held);
        assert ops.equals(Arrays.asList("3:true", "4:true"));
        ops.clear();
        p.release(held);
        assert ops.isEmpty();
        p.hold(original);
        ops.clear();
        p.release(Arrays.asList(input(3, "replacement", false), input(8, "touch", false)));
        assert ops.isEmpty();
        p.hold(original);
        ops.clear();
        p.hold(Arrays.asList(input(3, "buttons", true), input(4, "touch", false)));
        assert ops.equals(Arrays.asList("3:false"));
        ops.clear();
        p.release(held);
        assert ops.equals(Arrays.asList("3:true", "4:true"));
        ScreenPolicy failed = new ScreenPolicy((id, on) -> {
            if (!on && id == 4) throw new IllegalStateException("test failure");
            ops.add(id + ":" + on);
        });
        ops.clear();
        try {
            failed.hold(original);
            throw new AssertionError();
        } catch (IllegalStateException expected) {
            failed.release(Arrays.asList(input(3, "buttons", false), input(4, "touch", true)));
        }
        assert ops.equals(Arrays.asList("3:false", "3:true"));
        System.out.println("Screen policy passed");
    }
}
