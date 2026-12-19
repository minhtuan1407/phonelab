// Run the stock Telegram poller behind a private-chat-only Bot API endpoint.
package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	botTokenEnv = "ZEROCLAW_channels__telegram__home__bot_token"
	baseURLEnv  = "ZEROCLAW_channels__telegram__home__api_base_url"
	ownerGrant  = "peer_groups.telegram_home.external_peers"
)

var telegramToken = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)

func configuredOwner(ctx context.Context, binary, dir string) (int64, error) {
	// Let the same pinned executable parse its private config. Its get command
	// exits before the channel process starts and never polls Telegram.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, binary, "--config-dir", dir, "config", "get", ownerGrant, "--json")
	// Read the saved grant without inherited schema overrides or credentials.
	probe.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	out, err := probe.Output()
	var grant struct{ Path, Value string }
	var ids []string
	invalid := errors.New("Telegram requires one verified numeric owner in its private peer grant")
	if err != nil || json.Unmarshal(out, &grant) != nil || grant.Path != ownerGrant ||
		json.Unmarshal([]byte(grant.Value), &ids) != nil || len(ids) != 1 {
		return 0, invalid
	}
	id, err := strconv.ParseInt(ids[0], 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != ids[0] {
		return 0, invalid
	}
	return id, nil
}

func supervise(ctx context.Context, binary, dir string) error {
	token := os.Getenv(botTokenEnv)
	if !telegramToken.MatchString(token) || len(token) > 512 {
		return errors.New("private Telegram bot token is missing or invalid")
	}
	owner, err := configuredOwner(ctx, binary, dir)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("private Telegram listener could not start")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Keep the real token exclusively in the relay. The poller receives a
	// per-run loopback token with the same bot ID and Telegram's token grammar.
	botID, _, _ := strings.Cut(token, ":")
	localToken := botID + ":" + rand.Text()
	clientTransport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		IdleConnTimeout:       time.Minute,
		ResponseHeaderTimeout: time.Minute,
		MaxIdleConnsPerHost:   4,
	}
	defer clientTransport.CloseIdleConnections()
	server := &http.Server{
		Handler:           newRelay(localToken, token, owner, clientTransport),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			cancel()
		}
	}()
	defer server.Close()

	// OpenRC supervises this process. A normal stop gives the poller time to
	// exit. Linux also kills it if the parent dies before it can forward TERM.
	// Pdeathsig follows the creating OS thread, so retain it until Wait ends.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd := exec.CommandContext(ctx, binary, "--config-dir", dir, "channel", "start")
	cmd.Env = append(os.Environ(), baseURLEnv+"=http://"+listener.Addr().String(), botTokenEnv+"="+localToken, "TELEGRAM_ZEROCLAW_TOKEN=")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 4 * time.Second
	return cmd.Run()
}

func main() {
	if len(os.Args) != 5 || os.Args[1] != "--config-dir" || os.Args[3] != "channel" || os.Args[4] != "start" {
		fmt.Fprintln(os.Stderr, "usage: zeroclaw-private-telegram --config-dir DIRECTORY channel start")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := supervise(ctx, "/usr/local/bin/zeroclaw", os.Args[2]); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
