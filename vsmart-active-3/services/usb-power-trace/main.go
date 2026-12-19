// One-shot recorder for the Android host. All device interfaces are opened read-only.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

const logDir = "/data/adb/vsmart-usb-power/logs"
const captureLimit = 4 << 20

var sensitive = regexp.MustCompile("(?i)serialnumber|iserial|password|credential|token=|command line")
var meter = regexp.MustCompile("(?i)\\b(VSYS|VBUS|VBAT|IBAT|IBUS|ICHG)\\s*=\\s*-?[0-9]+(?:\\.[0-9]+)?\\s*(?:mV|mA|uV|uA|V|A)\\b")
var usbSubject = regexp.MustCompile("(?i)\\busb\\b|usb[0-9]|tcpc|type.?c|usbpd|musb|xhci|dwc[23]|\\bsd[a-z]\\b|\\bscsi\\b")
var usbAction = regexp.MustCompile("(?i)disconnect|connect|attach|detach|enumerat|device descriptor|not accepting address|over.?current|error|reset|new .*(?:speed|USB device)|I/O|synchroniz.*cache|power.role|vbus|vconn|source|sink")
var fault = regexp.MustCompile("(?i)kernel panic|watchdog (?:bite|bark|reset)|hard lockup|thermal shutdown|brown.?out|under.?voltage lockout|\\buvlo\\b|reboot: (?:power down|restarting system)|WDT status:|hw_status:|last boot reason:")

func clipped(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func kernelEvent(s string) string {
	if sensitive.MatchString(s) {
		return ""
	}
	if strings.Contains(strings.ToLower(s), "mt6370") {
		if meters := meter.FindAllString(s, 8); len(meters) > 0 {
			return strings.Join(meters, " ")
		}
	}
	if fault.MatchString(s) || (usbSubject.MatchString(s) && usbAction.MatchString(s)) {
		return clipped(strings.TrimSpace(s), 400)
	}
	return ""
}

func value(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return clipped(strings.TrimSpace(string(b)), 128)
}

func matches(pattern string) []string { paths, _ := filepath.Glob(pattern); return paths }

func sample(root string) map[string]string {
	result := map[string]string{}
	put := func(key, path string) {
		if v := value(path); v != "" {
			result[key] = v
		}
	}
	if fields := strings.Fields(value(filepath.Join(root, "proc/uptime"))); len(fields) > 0 {
		result["uptime_s"] = fields[0]
	}
	for _, d := range matches(filepath.Join(root, "sys/class/power_supply/*")) {
		for _, a := range strings.Fields("online present status capacity temp voltage_now current_now current_max input_current_limit") {
			put(filepath.Base(d)+"/"+a, filepath.Join(d, a))
		}
	}
	for _, class := range []string{"typec", "dual_role_usb"} {
		for _, d := range matches(filepath.Join(root, "sys/class", class, "*")) {
			for _, a := range []string{"power_role", "data_role", "mode"} {
				put(class+"/"+filepath.Base(d)+"/"+a, filepath.Join(d, a))
			}
		}
	}
	for _, d := range matches(filepath.Join(root, "sys/bus/usb/devices/*")) {
		if vid := value(filepath.Join(d, "idVendor")); vid != "" {
			result["usb/"+filepath.Base(d)] = vid + ":" + value(filepath.Join(d, "idProduct"))
		}
	}
	for _, p := range matches(filepath.Join(root, "sys/block/sd*/size")) {
		put("sectors/"+filepath.Base(filepath.Dir(p)), p)
	}
	put("wlan0/state", filepath.Join(root, "sys/class/net/wlan0/operstate"))
	put("charger_input_mV", filepath.Join(root, "sys/devices/platform/charger/ADC_Charger_Voltage"))
	return result
}

func writeEvent(f *os.File, kind string, data any) error {
	line, err := json.Marshal(map[string]any{"utc": time.Now().UTC().Format(time.RFC3339Nano), "kind": kind, "data": data})
	if err != nil {
		return err
	}
	if _, err = f.Write(append(line, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func lockDir(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("recorder in use: %w", err)
	}
	return f, nil
}

func pending(dir string) (boot, path string, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "pending"))
	if os.IsNotExist(err) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	fields := strings.Fields(string(b))
	if len(fields) != 2 || filepath.Base(fields[1]) != fields[1] || !strings.HasPrefix(fields[1], "capture-") || !strings.HasSuffix(fields[1], ".jsonl") {
		return "", "", errors.New("invalid pending capture")
	}
	return fields[0], filepath.Join(dir, fields[1]), nil
}

func setPending(dir, boot, path string) error {
	tmp, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err = fmt.Fprintln(tmp, boot, filepath.Base(path)); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), filepath.Join(dir, "pending")); err != nil {
		return err
	}
	return syncDir(dir)
}

func clearPending(dir string) error {
	if err := os.Remove(filepath.Join(dir, "pending")); err != nil {
		return err
	}
	return syncDir(dir)
}

func bootID(root string) (string, error) {
	v := value(filepath.Join(root, "proc/sys/kernel/random/boot_id"))
	if v == "" {
		return "", errors.New("boot ID unavailable")
	}
	return v, nil
}

func bootData(root, boot string) map[string]string {
	m := map[string]string{"boot_id": boot}
	for _, key := range []string{"ro.boot.bootreason", "sys.boot.reason"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		b, err := exec.CommandContext(ctx, filepath.Join(root, "system/bin/getprop"), key).Output()
		cancel()
		if v := strings.TrimSpace(string(b)); err == nil && v != "" {
			m[key] = clipped(v, 120)
		}
	}
	return m
}

func recoverLocked(root, dir, boot string) error {
	prior, path, err := pending(dir)
	if err != nil || path == "" || prior == boot {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	details := bootData(root, boot)
	details["previous_boot_id"] = prior
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() > 0 {
		var last [1]byte
		if _, err = f.ReadAt(last[:], info.Size()-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			if _, err = f.WriteString("\n"); err != nil {
				return err
			}
			details["previous_last_record"] = "incomplete"
		}
	}
	if err = writeEvent(f, "next_boot", details); err != nil {
		return err
	}
	paths := []string{filepath.Join(root, "proc/aed/reboot-reason"), filepath.Join(root, "proc/last_kmsg")}
	for _, prefix := range []string{"console-", "dmesg-"} {
		paths = append(paths, matches(filepath.Join(root, "sys/fs/pstore", prefix+"*"))...)
	}
	for _, p := range paths {
		in, openErr := os.Open(p)
		if openErr != nil {
			continue
		}
		scanner := bufio.NewScanner(io.LimitReader(in, 4<<20))
		scanner.Buffer(make([]byte, 4096), 256<<10)
		evidence := []string{}
		for scanner.Scan() {
			line := scanner.Text()
			if fault.MatchString(line) && !sensitive.MatchString(line) {
				evidence = append(evidence, clipped(line, 400))
				if len(evidence) > 20 {
					evidence = evidence[1:]
				}
			}
		}
		src := map[string]any{"source": filepath.Base(p), "matching_lines": evidence}
		if err := scanner.Err(); err != nil {
			src["read_error"] = err.Error()
		}
		in.Close()
		if err = writeEvent(f, "previous_kernel", src); err != nil {
			return err
		}
	}
	return clearPending(dir)
}

func recoverBoot(root, dir string) error {
	if _, err := os.Stat(filepath.Join(dir, "pending")); os.IsNotExist(err) {
		return nil
	}
	lock, err := lockDir(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	boot, err := bootID(root)
	if err != nil {
		return err
	}
	return recoverLocked(root, dir, boot)
}

func capture(root, dir string, duration time.Duration) error {
	lock, err := lockDir(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	boot, err := bootID(root)
	if err != nil {
		return err
	}
	if err = recoverLocked(root, dir, boot); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "capture-"+time.Now().UTC().Format("20060102T150405.000000000Z")+"-*.jsonl")
	if err != nil {
		return err
	}
	defer f.Close()
	if err = writeEvent(f, "start", bootData(root, boot)); err != nil {
		return err
	}
	if err = setPending(dir, boot, f.Name()); err != nil {
		return err
	}
	// Keep the current run and the three preceding runs. Only our capture files expire.
	names := matches(filepath.Join(dir, "capture-*.jsonl"))
	sort.Strings(names)
	prior := []string{}
	for _, p := range names {
		if p != f.Name() {
			prior = append(prior, p)
		}
	}
	for len(prior) > 3 {
		if err = os.Remove(prior[0]); err != nil {
			return err
		}
		prior = prior[1:]
	}
	fmt.Println(f.Name())
	fd, openErr := syscall.Open(filepath.Join(root, "dev/kmsg"), syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if openErr == nil {
		defer syscall.Close(fd)
		_, err = syscall.Seek(fd, 0, io.SeekEnd)
		if err != nil {
			return err
		}
	} else if err = writeEvent(f, "kernel_reader_error", openErr.Error()); err != nil {
		return err
	}
	// A stalled charger or battery sysfs read must not stall the independent kernel reader.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	samples := make(chan map[string]string)
	go func() {
		for {
			row := sample(root)
			select {
			case samples <- row:
			case <-ctx.Done():
				return
			}
			select {
			case <-time.After(500 * time.Millisecond):
			case <-ctx.Done():
				return
			}
		}
	}()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	timer := time.NewTimer(duration)
	defer timer.Stop()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(signals)
	next := time.Now().Add(500 * time.Millisecond)
	buf := make([]byte, 64<<10)
	stopfile := f.Name() + ".stop"
	reason := "time limit"
loop:
	for {
		select {
		case <-signals:
			reason = "signal"
			break loop
		case <-timer.C:
			break loop
		case row := <-samples:
			if err = writeEvent(f, "sample", row); err != nil {
				return err
			}
		case now := <-tick.C:
			for n := 0; fd >= 0 && n < 256; n++ {
				size, readErr := syscall.Read(fd, buf)
				if readErr == syscall.EAGAIN {
					break
				}
				if readErr == syscall.EPIPE {
					if err = writeEvent(f, "kernel_gap", "ring buffer overran"); err != nil {
						return err
					}
					continue
				}
				if readErr == syscall.EINTR {
					continue
				}
				if readErr != nil || size == 0 {
					if err = writeEvent(f, "kernel_reader_error", fmt.Sprint(readErr)); err != nil {
						return err
					}
					fd = -1
					break
				}
				header, msg, ok := strings.Cut(string(buf[:size]), ";")
				msg, _, _ = strings.Cut(msg, "\n")
				if event := kernelEvent(msg); ok && event != "" {
					if err = writeEvent(f, "kernel", map[string]string{"header": header, "event": event}); err != nil {
						return err
					}
				}
			}
			if !now.Before(next) {
				if _, e := os.Stat(stopfile); e == nil {
					reason = "requested"
					break loop
				}
				info, e := f.Stat()
				if e != nil {
					return e
				}
				if info.Size() >= captureLimit {
					reason = "size limit"
					break loop
				}
				next = time.Now().Add(500 * time.Millisecond)
			}
		}
	}
	if err = writeEvent(f, "end", reason); err != nil {
		return err
	}
	os.Remove(stopfile)
	if reason == "signal" {
		// Android can terminate processes during an orderly shutdown.
		// Preserve the marker so the next boot can append its reset evidence.
		return nil
	}
	return clearPending(dir)
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: usb-power-trace start|recover|status|stop")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "start":
		err = capture("/", logDir, 15*time.Minute)
	case "recover":
		err = recoverBoot("/", logDir)
	case "status", "stop":
		var boot, path string
		boot, path, err = pending(logDir)
		if err == nil {
			if path == "" {
				fmt.Println("no pending capture")
			} else if os.Args[1] == "stop" {
				err = os.WriteFile(path+".stop", nil, 0600)
			} else {
				fmt.Println(boot, path)
			}
		}
	default:
		err = errors.New("unknown command")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
