// alpine-init is a native PID1 entry. Merely installing or preparing it never
// changes the running system's boot entry or launches a reboot timer.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"homelab/ufi-router/internal/bootroot"
)

func runtimeLayout() bootroot.Layout {
	if _, e := os.Stat("/.debian/var/lib/ufi-alpine/trial.json"); e == nil {
		l := bootroot.DefaultLayout("/.debian")
		l.Target = "/"
		return l
	}
	return bootroot.DefaultLayout("/")
}

func watchdog() error {
	if os.Geteuid() != 0 || os.Getpid() == 1 {
		return errors.New("watchdog requires root child")
	}
	return bootroot.WatchTrial(context.Background(), runtimeLayout(), 180*time.Second, func() error { return syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART) })
}

func debianFallback(err error) {
	fmt.Fprintln(os.Stderr, "Alpine preparation rejected; starting Debian:", err)
	if e := syscall.Exec("/sbin/init", []string{"/sbin/init"}, os.Environ()); e != nil {
		fmt.Fprintln(os.Stderr, "Debian init:", e)
		for {
			time.Sleep(time.Hour)
		}
	}
}

func early() {
	if os.Getpid() != 1 || os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "native root PID1 required")
		os.Exit(1)
	}
	if e := bootroot.MountEarlyFilesystems(); e != nil {
		debianFallback(e)
	}
	if !bootroot.BoardMatches() {
		debianFallback(errors.New("board mismatch"))
	}
	if e := bootroot.MountBoot(); e != nil {
		debianFallback(e)
	}
	l := bootroot.DefaultLayout("/")
	r, e := bootroot.ReadRecord(l)
	if e != nil {
		debianFallback(e)
	}
	if r.Phase == "booting" {
		if e = bootroot.RecoverTrial(l); e != nil {
			debianFallback(e)
		}
		debianFallback(errors.New("previous trial was not confirmed"))
	}
	if e = bootroot.VerifyActive(l, true); e != nil {
		if r.Phase == "armed" {
			if recovery := bootroot.RecoverTrial(l); recovery != nil {
				fmt.Fprintln(os.Stderr, "fallback configuration:", recovery)
			}
		}
		debianFallback(e)
	}
	trial := r.Phase == "armed"
	if trial {
		if e = bootroot.MarkBooting(l); e != nil {
			debianFallback(e)
		}
	}
	if e = bootroot.SwitchRoot(l.Target); e != nil {
		var transition *bootroot.TransitionError
		if !errors.As(e, &transition) {
			bootroot.RecoverTrial(l)
			debianFallback(e)
		}
		recovery := runtimeLayout()
		recovery.BootFile = transition.BootFile
		recoverAndRestart(recovery, e)
	}
	if trial {
		cmd := exec.Command(bootroot.InitPath, "watchdog")
		cmd.Env = os.Environ()
		cmd.Stdin = nil
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if e = cmd.Start(); e != nil {
			recoverAndRestart(runtimeLayout(), e)
		}
	}
	if e = syscall.Exec("/sbin/init", []string{"/sbin/init"}, os.Environ()); e != nil {
		recoverAndRestart(runtimeLayout(), e)
	}
}

func recoverAndRestart(l bootroot.Layout, cause error) {
	fmt.Fprintln(os.Stderr, "Alpine startup failed:", cause)
	if e := bootroot.RestoreBootFailureAndRestart(l, func() error { return syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART) }); e != nil {
		fmt.Fprintln(os.Stderr, "recovery failed:", e)
		for {
			time.Sleep(time.Hour)
		}
	}
	for {
		time.Sleep(time.Hour)
	}
}

func main() {
	if len(os.Args) == 1 {
		early()
		return
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "root required")
		os.Exit(1)
	}
	l := runtimeLayout()
	var e error
	switch os.Args[1] {
	case "prepare":
		_, e = bootroot.PrepareTrial(l)
	case "activate":
		e = bootroot.ActivateTrial(l)
	case "confirm":
		cmdline, _ := os.ReadFile("/proc/cmdline")
		pid1, _ := os.Readlink("/proc/1/exe")
		if l.Target != "/" || !strings.Contains(string(cmdline), "init="+bootroot.InitPath) || !strings.HasSuffix(pid1, "/busybox") {
			e = errors.New("native Alpine startup not established")
		} else {
			e = bootroot.ConfirmTrial(l)
		}
	case "recover":
		e = bootroot.RecoverTrial(l)
	case "watchdog":
		e = watchdog()
	case "verify":
		_, e = bootroot.ValidateRoot(l)
	case "device-check":
		e = bootroot.CheckBootDevice("/dev/mmcblk0", "/dev/mmcblk0p14")
	default:
		e = errors.New("unknown mode")
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
	fmt.Println("Alpine boot operation verified:", os.Args[1])
}
