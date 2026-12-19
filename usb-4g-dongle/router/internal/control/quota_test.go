package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Run only in an explicitly supplied, small tmpfs. This never fills the
// machine's real root filesystem or the dongle's live configuration volume.
func TestRealStoreENOSPCPreservesCheckpoint(t *testing.T) {
	base := os.Getenv("UFI_CONTROL_TEST_FS")
	if base == "" {
		t.Skip("requires a dedicated tmpfs of at most 4 MiB")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(base, &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type != 0x01021994 || fs.Blocks*uint64(fs.Bsize) > 4*1024*1024 {
		t.Fatal("refusing to fill an uncontrolled filesystem")
	}
	dir, err := os.MkdirTemp(base, "ufi-quota-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	s := NewFileStore(filepath.Join(dir, "state"))
	p := Pending{ID: testID, Before: Checkpoint{Config: initialConfig()}, Desired: changedConfig()}
	if err = s.Save(p); err != nil {
		t.Fatal(err)
	}
	if err = syscall.Statfs(base, &fs); err != nil {
		t.Fatal(err)
	}
	free := int(fs.Bavail) * int(fs.Bsize)
	if free < 16384 {
		t.Fatal("test filesystem starts too full")
	}
	filler := filepath.Join(dir, "quota-fill")
	if err = os.WriteFile(filler, make([]byte, free-8192), 0600); err != nil {
		t.Fatal(err)
	}
	replacement := p
	replacement.Before.Profiles = map[string][]byte{"large": []byte(strings.Repeat("x", 30000))}
	if err = s.Save(replacement); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("expected partial-write ENOSPC, got %v", err)
	}
	old, err := s.Load()
	if err != nil || old.ID != p.ID || len(old.Before.Profiles) != 0 {
		t.Fatalf("original checkpoint damaged: %+v %v", old, err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "state"))
	if len(entries) != 1 {
		t.Fatal("partial temporary file was retained")
	}
	if err = syscall.Statfs(base, &fs); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filler, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(make([]byte, int(fs.Bavail)*int(fs.Bsize)))
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	b := &fakeBackend{current: initialConfig()}
	m := NewManager(b, NewFileStore(filepath.Join(dir, "second-state")), nil)
	_, err = m.Propose(context.Background(), changedConfig(), testID)
	if err == nil || b.applies != 0 || b.restores != 0 {
		t.Fatal("network changed despite an unwritable checkpoint")
	}
}
