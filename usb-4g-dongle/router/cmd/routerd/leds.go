package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"homelab/ufi-router/internal/control"
	"homelab/ufi-router/internal/ledstatus"
)

func leds(args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("status_lights_require_their_service")
	}
	if err := hardware(); err != nil {
		return err
	}
	flags := flag.NewFlagSet("leds", flag.ContinueOnError)
	fault := flags.Bool("fault", false, "mark a stopped watcher as unavailable")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected_status_light_argument")
	}
	dir := "/run/ufi-router-leds"
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	wait := time.Duration(0)
	if *fault {
		wait = 2 * time.Second
	}
	lock, err := ledstatus.AcquireLock(filepath.Join(dir, "writer.lock"), wait)
	if err != nil {
		return err
	}
	defer lock.Close()
	driver, err := ledstatus.NewDriver("/sys/class/leds")
	if err != nil {
		return err
	}
	save := func(state ledstatus.State) error {
		value := struct {
			ledstatus.State
			ChangedAt time.Time `json:"changed_at"`
		}{state, time.Now().UTC()}
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if err = control.WritePrivate(filepath.Join(dir, "status.json"), append(data, '\n')); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(state)
	}
	markFault := func() error {
		state := ledstatus.Fault("monitor_stopped")
		if err := driver.Apply(state); err != nil {
			return err
		}
		return save(state)
	}
	if *fault {
		return markFault()
	}
	defer markFault()
	ca, err := os.ReadFile("/etc/ufi-router/ca.crt")
	if err != nil {
		return err
	}
	probe, err := ledstatus.NewHTTPSProbe(ca, "https://127.0.0.1:8443/")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	uptime, _ := os.ReadFile("/proc/uptime")
	poller := ledstatus.NewPoller(control.NewUnixController("/run/ufi-router-control/control.sock"), probe, driver, ledstatus.StartedAt(time.Now(), string(uptime)))
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var previous ledstatus.State
	for {
		state, err := poller.Step(ctx, time.Now())
		if err != nil {
			return err
		}
		if state != previous {
			if err = save(state); err != nil {
				return err
			}
			previous = state
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
