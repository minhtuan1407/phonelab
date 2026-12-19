package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"homelab/ufi-router/internal/terminal"
)

func terminalHelper(args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("terminal helper requires root")
	}
	if err := hardware(); err != nil {
		return err
	}
	flags := flag.NewFlagSet("terminal-helper", flag.ContinueOnError)
	socket := flags.String("socket", "/run/ufi-router-terminal/terminal.sock", "private terminal socket")
	webUser := flags.String("web-user", "ufi-router", "authorized local web account")
	if err := flags.Parse(args); err != nil {
		return err
	}
	account, err := user.Lookup(*webUser)
	if err != nil {
		return errors.New("terminal web account unavailable")
	}
	uid, e1 := strconv.ParseUint(account.Uid, 10, 32)
	gid, e2 := strconv.Atoi(account.Gid)
	if e1 != nil || e2 != nil || uid == 0 {
		return errors.New("invalid terminal web account")
	}
	dir := filepath.Dir(*socket)
	if os.MkdirAll(dir, 0750) != nil || os.Chown(dir, 0, gid) != nil || os.Chmod(dir, 0750) != nil {
		return errors.New("terminal runtime unavailable")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return terminal.Serve(ctx, *socket, terminal.Options{AllowedUID: uint32(uid), GroupID: gid})
}
