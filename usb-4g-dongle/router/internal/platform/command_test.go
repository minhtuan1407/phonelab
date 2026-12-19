package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCommandFixture(t *testing.T) {
	if os.Getenv("UFI_COMMAND_FIXTURE") != "1" {
		return
	}
	switch os.Args[len(os.Args)-1] {
	case "large":
		fmt.Print(strings.Repeat("x", 65537))
	case "error":
		fmt.Fprint(os.Stderr, "fixture-sensitive-password")
		os.Exit(3)
	case "wait":
		time.Sleep(10 * time.Second)
	case "ok":
		fmt.Print("observed")
	}
	os.Exit(0)
}

func fixtureRunner(t *testing.T) (*ExecRunner, string) {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := NewExecRunner()
	r.allowed = map[string]bool{program: true}
	r.extraEnv = []string{"UFI_COMMAND_FIXTURE=1"}
	return r, program
}

func TestCommandsRejectUnreviewedExecutable(t *testing.T) {
	r := NewExecRunner()
	if _, err := r.Run(context.Background(), "/bin/sh", "-c", "exit 0"); err == nil {
		t.Fatal("shell admitted")
	}
}

func TestCommandOutputIsBounded(t *testing.T) {
	r, p := fixtureRunner(t)
	data, err := r.Run(context.Background(), p, "-test.run=TestCommandFixture", "--", "large")
	if !errors.Is(err, ErrOutputTruncated) || len(data) != 65536 {
		t.Fatalf("size=%d err=%v", len(data), err)
	}
}

func TestCommandErrorsCannotDiscloseStderr(t *testing.T) {
	r, p := fixtureRunner(t)
	data, err := r.Run(context.Background(), p, "-test.run=TestCommandFixture", "--", "error")
	if err == nil || len(data) != 0 || strings.Contains(err.Error(), "fixture-sensitive-password") {
		t.Fatal("stderr leaked")
	}
}

func TestCommandDeadlineStopsChild(t *testing.T) {
	r, p := fixtureRunner(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := r.Run(ctx, p, "-test.run=TestCommandFixture", "--", "wait")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("%v", err)
	}
}

func TestReviewedCommandReturnsObservedOutput(t *testing.T) {
	r, p := fixtureRunner(t)
	data, err := r.Run(context.Background(), p, "-test.run=TestCommandFixture", "--", "ok")
	if err != nil || string(data) != "observed" {
		t.Fatalf("%q %v", data, err)
	}
}
