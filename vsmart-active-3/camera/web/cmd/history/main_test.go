package main

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRetentionConfinedToArchive(t *testing.T) {
	const now = 1797223238000
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	const expired = "1797136777000-60000-a.mp4"
	const crossing = "1797136779000-60000-v.mp4"
	const fresh = "1797223100000-60000-a.mp4"
	for _, name := range []string{expired, expired + ".part", crossing, fresh, "unrelated.mp4", "other.part", fresh + ".part"} {
		if err = os.WriteFile(dir.Name()+"/"+name, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("unrelated.mp4", dir.Name()+"/1797223000000-60000-v.mp4"); err != nil {
		t.Fatal(err)
	}
	items, err := list(dir, now, true)
	if err != nil || len(items) != 2 || items[0].Name != crossing || !items[1].Audio {
		t.Fatalf("unexpected list %v %v", items, err)
	}
	for _, name := range []string{expired, expired + ".part"} {
		if _, err := dir.Stat(name); !os.IsNotExist(err) {
			t.Fatal("expired file remains")
		}
	}
	for _, name := range []string{"other.part", "unrelated.mp4", fresh + ".part"} {
		if _, err := dir.Stat(name); err != nil {
			t.Fatal("unexpected deletion")
		}
	}
	f, err := dir.OpenFile(fresh, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(capacity); err != nil {
		t.Fatal(err)
	}
	f.Close()
	items, err = list(dir, now, true)
	if err != nil || len(items) != 1 || items[0].Name != fresh {
		t.Fatal("capacity pruning")
	}
}

func TestPrivateRecorder(t *testing.T) {
	r := recorder{secret: strings.Repeat("k", 64)}
	for _, tc := range []struct {
		path, key string
		want      int
	}{
		{"/api/history", "", 403}, {"/api/history", "invalid", 403}, {"/api/history", r.secret, 200},
		{"/api/history/../file", r.secret, 404}, {"/api/history/1797223100000-60000-a.mp4", r.secret, 404},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.Header.Set("X-History-Key", tc.key)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatal(w.Code)
		}
	}
}

func TestCoolingDoesNotForceDiskScan(t *testing.T) {
	now := time.Unix(1797223238, 0)
	r := recorder{id: 123}
	if !r.scanDue(now) {
		t.Fatal("a new recorder needs an index")
	}
	r.indexedID, r.scannedAt = r.id, now
	r.state.Items = []item{{Start: now.UnixMilli() - 60000, Duration: 60000}}
	r.update("recording", true, 10)
	for elapsed := 5 * time.Second; elapsed < time.Minute; elapsed += 5 * time.Second {
		r.update("cooling", false, 0)
		if r.scanDue(now.Add(elapsed)) || len(r.state.Items) != 1 || r.state.Audio || r.state.FPS != 0 {
			t.Fatalf("unexpected HDD work or stale recording status at %v", elapsed)
		}
	}
	r.update("off", false, 0)
	if !r.scanDue(now.Add(time.Minute)) {
		t.Fatal("retention still runs when capture is off")
	}
	r.id++
	if !r.scanDue(now.Add(10 * time.Second)) {
		t.Fatal("a different mount must be checked immediately")
	}
	r.id--
	r.update("offline", false, 0)
	if !r.scanDue(now.Add(15*time.Second)) || len(r.state.Items) != 0 {
		t.Fatal("a lost drive must invalidate the cached index even if its ID is reused")
	}
}

func TestBadPacket(t *testing.T) {
	for _, data := range [][]byte{{1}, make([]byte, 13), {8, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 1, 1}} {
		var s stream
		if s.accept(data, time.Now()) == nil {
			t.Fatal("malformed packet accepted")
		}
	}
}
