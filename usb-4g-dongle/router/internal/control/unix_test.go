package control

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func unixFixture(t *testing.T, allowedUID uint32) (*UnixController, *Service, string) {
	t.Helper()
	service, _, _, _, _ := newServiceFixture(t)
	socket := filepath.Join(t.TempDir(), "control.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ServeUnix(ctx, socket, allowedUID, service) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("unix listener did not stop")
		}
	})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if info, err := os.Stat(socket); err == nil && info.Mode()&os.ModeSocket != 0 {
			return NewUnixController(socket), service, socket
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("socket not created")
	return nil, nil, ""
}

func TestUnixTransportChecksPeerUID(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root is intentionally authorized for local recovery")
	}
	client, _, _ := unixFixture(t, uint32(os.Getuid()+1))
	if _, err := client.Status(context.Background()); err == nil {
		t.Fatal("wrong peer uid obtained status")
	}
}

func TestUnixTransportReturnsOnlyPublicSettings(t *testing.T) {
	client, _, socket := unixFixture(t, uint32(os.Getuid()))
	cfg, err := client.Settings(context.Background())
	if err != nil || cfg.WiFi.SSID != "UFI-Test" || cfg.WiFi.Password != "" || cfg.Cellular.Password != "" {
		t.Fatalf("unsafe/missing reply %v", err)
	}
	info, _ := os.Stat(socket)
	if info.Mode().Perm() != 0660 {
		t.Fatal("socket permissions too broad")
	}
}

func TestUnixTransportRejectsUnknownCommandsAndTrailingJSON(t *testing.T) {
	_, service, socket := unixFixture(t, uint32(os.Getuid()))
	for _, body := range []string{"{\"method\":\"exec\",\"command\":\"unsafe\"}\n", "{\"method\":\"status\"} {}\n"} {
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(time.Second))
		conn.Write([]byte(body))
		buffer := make([]byte, 1024)
		n, _ := conn.Read(buffer)
		conn.Close()
		if !strings.Contains(string(buffer[:n]), "error") {
			t.Fatal("unreviewed request accepted")
		}
	}
	status, _ := service.Status(context.Background())
	if len(status.Operations) != 0 {
		t.Fatal("invalid transport request produced operation")
	}
}

func TestUnixTransportQueuesBoundedOperations(t *testing.T) {
	client, service, _ := unixFixture(t, uint32(os.Getuid()))
	op, err := client.Submit(context.Background(), Action{Kind: "cellular_connect"})
	if err != nil || op.State != "queued" {
		t.Fatalf("%+v %v", op, err)
	}
	result := awaitOperation(t, service, op.ID)
	if result.Result != "data_connected" {
		t.Fatalf("%+v", result)
	}
}

func TestUnixTransportStillRejectsOversizedReplies(t *testing.T) {
	client, service, _ := unixFixture(t, uint32(os.Getuid()))
	service.mu.Lock()
	service.operations = []Operation{{ID: strings.Repeat("a", 32), Kind: "cellular_balance", State: "completed", Result: strings.Repeat("\x00", maxControlReplyBytes/6+1)}}
	service.mu.Unlock()
	if _, err := client.Status(context.Background()); err == nil {
		t.Fatal("reply above the fixed transport limit accepted")
	}
}
