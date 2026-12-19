package ledstatus

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var names = [3]string{"red:power", "green:wlan", "blue:wan"}

type Driver struct{ root string }

func NewDriver(root string) (*Driver, error) {
	d := &Driver{root: root}
	// Validate the complete board before any output; never discover arbitrary LEDs.
	for _, name := range names {
		maximum, err := d.read(name, "max_brightness")
		if err != nil || maximum != "1" {
			return nil, errors.New("expected_binary_status_leds_unavailable")
		}
		triggers, err := d.read(name, "trigger")
		if err != nil || !strings.Contains(triggers, "none") || !strings.Contains(triggers, "timer") {
			return nil, errors.New("required_led_triggers_unavailable")
		}
	}
	return d, nil
}

func (d *Driver) read(name, file string) (string, error) {
	f, err := os.Open(filepath.Join(d.root, name, file))
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(data) > 4096 {
		return "", errors.New("invalid_led_attribute")
	}
	return strings.TrimSpace(string(data)), nil
}

func (d *Driver) write(name, file, value string) error {
	// Attributes must already exist. A missing trigger must not become a file.
	f, err := os.OpenFile(filepath.Join(d.root, name, file), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value + "\n")
	closed := f.Close()
	if err != nil {
		return err
	}
	return closed
}

func timing(pattern Pattern) (on, off int, valid bool) {
	switch pattern {
	case Off, On:
		return 0, 0, true
	case Slow:
		return 500, 500, true
	case Fast:
		return 150, 150, true
	case Pulse:
		return 100, 1900, true
	default:
		return 0, 0, false
	}
}

func activeTrigger(value, trigger string) bool {
	return value == trigger || strings.Contains(value, "["+trigger+"]")
}

func (d *Driver) matches(name string, pattern Pattern) bool {
	trigger, err := d.read(name, "trigger")
	if err != nil {
		return false
	}
	if pattern == Off || pattern == On {
		brightness, err := d.read(name, "brightness")
		want := "0"
		if pattern == On {
			want = "1"
		}
		return err == nil && activeTrigger(trigger, "none") && brightness == want
	}
	on, off, _ := timing(pattern)
	a, ea := d.read(name, "delay_on")
	b, eb := d.read(name, "delay_off")
	return activeTrigger(trigger, "timer") && ea == nil && eb == nil && a == strconv.Itoa(on) && b == strconv.Itoa(off)
}

func (d *Driver) Apply(state State) error {
	patterns := [3]Pattern{state.Red, state.Green, state.Blue}
	for _, pattern := range patterns {
		if _, _, valid := timing(pattern); !valid {
			return errors.New("invalid_led_pattern")
		}
	}
	for i, name := range names {
		pattern := patterns[i]
		if d.matches(name, pattern) {
			continue
		}
		if err := d.write(name, "trigger", "none"); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		brightness := "1"
		if pattern == Off {
			brightness = "0"
		}
		if err := d.write(name, "brightness", brightness); err != nil {
			return err
		}
		if pattern == Off || pattern == On {
			continue
		}
		on, off, _ := timing(pattern)
		if err := d.write(name, "trigger", "timer"); err != nil {
			return err
		}
		if err := d.write(name, "delay_on", strconv.Itoa(on)); err != nil {
			return err
		}
		if err := d.write(name, "delay_off", strconv.Itoa(off)); err != nil {
			return err
		}
	}
	return nil
}
