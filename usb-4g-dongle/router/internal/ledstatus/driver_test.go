package ledstatus

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func boardFixture(t *testing.T) (string, *Driver) {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"red:power", "green:wlan", "blue:wan", "mmc0::"} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for file, value := range map[string]string{"max_brightness": "1\n", "brightness": "0\n", "trigger": "[none] timer\n", "delay_on": "500\n", "delay_off": "500\n"} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	d, err := NewDriver(root)
	if err != nil {
		t.Fatal(err)
	}
	return root, d
}

func readFixture(t *testing.T, root, name, file string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDriverUsesBinaryLimitsAndLeavesStorageLEDAlone(t *testing.T) {
	root, d := boardFixture(t)
	if err := d.Apply(State{Fast, On, Pulse, "fixture"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, file, want string }{
		{"red:power", "trigger", "timer\n"}, {"red:power", "delay_on", "150\n"}, {"red:power", "delay_off", "150\n"},
		{"green:wlan", "brightness", "1\n"}, {"blue:wan", "delay_on", "100\n"}, {"blue:wan", "delay_off", "1900\n"},
		{"mmc0::", "trigger", "[none] timer\n"}, {"mmc0::", "brightness", "0\n"},
	} {
		if got := readFixture(t, root, tc.name, tc.file); got != tc.want {
			t.Fatalf("%s/%s=%q, want %q", tc.name, tc.file, got, tc.want)
		}
	}
}

func TestRepeatedPatternDoesNotResetTheKernelTimerAndDriftIsRepaired(t *testing.T) {
	root, d := boardFixture(t)
	state := State{Off, On, Pulse, "ready"}
	if err := d.Apply(state); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(1000000000, 0)
	trigger := filepath.Join(root, "blue:wan", "trigger")
	if err := os.Chtimes(trigger, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := d.Apply(state); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(trigger)
	if !info.ModTime().Equal(stamp) {
		t.Fatal("an unchanged blink pattern was rewritten")
	}
	if err := os.WriteFile(trigger, []byte("none\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.Apply(state); err != nil {
		t.Fatal(err)
	}
	if got := readFixture(t, root, "blue:wan", "trigger"); got != "timer\n" {
		t.Fatal("owned trigger drift was not repaired")
	}
}

func TestInvalidPatternAndWrongDeviceLimitsCannotWrite(t *testing.T) {
	root, d := boardFixture(t)
	if err := d.Apply(State{On, Pattern("invalid"), Off, "invalid"}); err == nil {
		t.Fatal("invalid pattern accepted")
	}
	if got := readFixture(t, root, "red:power", "brightness"); got != "0\n" {
		t.Fatal("validation happened after a write")
	}
	if err := os.WriteFile(filepath.Join(root, "blue:wan", "max_brightness"), []byte("255\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewDriver(root); err == nil {
		t.Fatal("a non-binary LED was accepted")
	}
}
