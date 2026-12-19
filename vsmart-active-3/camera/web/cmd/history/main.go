package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const root = "/mnt/hdd"
const enabled = "/native/config/camera/settings/record-24h"
const minFree = 10_000_000_000
const capacity = 16_000_000_000

var device = regexp.MustCompile(`^/dev/block/sd[a-z][0-9]+$`)
var nameRE = regexp.MustCompile(`^([0-9]{13})-([0-9]{4,6})-([av])\.mp4$`)

type item struct {
	Start    int64  `json:"start"`
	Duration int64  `json:"duration"`
	Name     string `json:"name"`
	Audio    bool   `json:"audio"`
	size     int64
}
type status struct {
	State   string  `json:"state"`
	Items   []item  `json:"items"`
	Audio   bool    `json:"audio"`
	FPS     float64 `json:"fps"`
	Checked int64   `json:"checked"`
}
type recorder struct {
	sync.RWMutex
	state         status
	indexedID     uint64
	scannedAt     time.Time
	mount         string
	id            uint64
	token, secret string
}

func mounted() (string, uint64, error) {
	bad := errors.New("missing or unexpected HDD")
	b, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return "", 0, bad
	}
	dev := ""
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[1] != root {
			continue
		}
		if dev != "" || !device.MatchString(f[0]) || f[2] != "fuseblk" || !strings.HasPrefix(f[3], "rw,") {
			return "", 0, bad
		}
		dev = f[0]
	}
	var stat syscall.Stat_t
	var fs syscall.Statfs_t
	if dev == "" || syscall.Stat(root, &stat) != nil || syscall.Statfs(root, &fs) != nil || fs.Type != 0x65735546 {
		return "", 0, bad
	}
	return dev, uint64(stat.Dev), nil
}

// Check the enrolled NTFS serial before opening the archive directory. Never
// create parent directories, even momentarily, on Android's internal storage.
func (r *recorder) disk() error {
	dev, id, e := mounted()
	if e != nil {
		return e
	}
	if r.mount != dev || r.id != id {
		f, err := os.Open(dev)
		if err != nil {
			return err
		}
		var boot [512]byte
		_, err = io.ReadFull(f, boot[:])
		f.Close()
		if err != nil || string(boot[3:11]) != "NTFS    " || binary.LittleEndian.Uint64(boot[72:80]) != 0xA011B022C033D044 {
			return errors.New("wrong volume")
		}
		r.mount, r.id = dev, id
	}
	return nil
}

func openDisk(id uint64, create bool) (*os.Root, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	st, err := dir.Stat(".")
	if err != nil || uint64(st.Sys().(*syscall.Stat_t).Dev) != id {
		return nil, errors.New("mount changed")
	}
	if create {
		if err = dir.Mkdir(".vsmart-camera", 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
	}
	st, err = dir.Lstat(".vsmart-camera")
	if err != nil || !st.IsDir() || uint64(st.Sys().(*syscall.Stat_t).Dev) != id {
		return nil, errors.New("archive unavailable")
	}
	return dir.OpenRoot(".vsmart-camera")
}

func parse(name string) (item, bool) {
	m := nameRE.FindStringSubmatch(name)
	if m == nil {
		return item{}, false
	}
	start, _ := strconv.ParseInt(m[1], 10, 64)
	duration, _ := strconv.ParseInt(m[2], 10, 64)
	return item{Start: start, Duration: duration, Name: name, Audio: m[3] == "a"}, duration >= 1000 && duration <= 120000
}
func list(dir *os.Root, now int64, prune bool) ([]item, error) {
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	files, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return nil, err
	}
	items := []item{}
	var size int64
	for _, file := range files {
		if !file.Type().IsRegular() {
			continue
		}
		name := file.Name()
		if strings.HasSuffix(name, ".part") {
			if it, ok := parse(strings.TrimSuffix(name, ".part")); prune && ok && it.Start < now-86400000 {
				if err := dir.Remove(name); err != nil {
					return nil, err
				}
			}
			continue
		}
		it, ok := parse(name)
		if !ok {
			continue
		}
		if it.Start+it.Duration <= now-86400000 {
			if prune {
				if err := dir.Remove(name); err != nil {
					return nil, err
				}
			}
			continue
		}
		if it.Start > now+5000 {
			continue
		}
		info, err := dir.Lstat(name)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		it.size = info.Size()
		size += it.size
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Start < items[j].Start })
	for prune && size > capacity && len(items) > 0 {
		if err := dir.Remove(items[0].Name); err != nil {
			return nil, err
		}
		size -= items[0].size
		items = items[1:]
	}
	return items, nil
}

// Heat checks retry every five seconds. Keep the minute retention interval
// during a pause and invalidate the index immediately on a disk change.
func (r *recorder) scanDue(now time.Time) bool {
	return r.id != r.indexedID || r.scannedAt.IsZero() || now.Sub(r.scannedAt) >= time.Minute
}

func (r *recorder) refresh(create bool) error {
	if err := r.disk(); err != nil {
		return err
	}
	dir, err := openDisk(r.id, create)
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := list(dir, time.Now().UnixMilli(), true)
	if err != nil {
		return err
	}
	r.Lock()
	r.state.Items = entries
	r.indexedID = r.id
	r.scannedAt = time.Now()
	r.Unlock()
	return nil
}
func room() bool {
	var fs syscall.Statfs_t
	return syscall.Statfs(root, &fs) == nil && fs.Type == 0x65735546 && fs.Bavail*uint64(fs.Bsize) > minFree
}

func (r *recorder) publish(c *clip, end int64) error {
	if err := r.disk(); err != nil || !room() {
		return errors.New("storage unavailable")
	}
	dir, err := openDisk(r.id, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	suffix := "v"
	if len(c.audio) > 0 {
		suffix = "a"
	}
	name := fmt.Sprintf("%d-%d-%s.mp4", c.wall, (end-c.start)/1000, suffix)
	if _, ok := parse(name); !ok {
		return errors.New("clip length")
	}
	// Only finalized names are ever indexed. Both ends of the rename use
	// the same open directory descriptor, including during USB disconnects.
	d, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	temp := name + ".part"
	f, err := dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(temp)
	w := bufio.NewWriterSize(f, 256<<10)
	err = c.encode(w, end)
	if err == nil {
		err = w.Flush()
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if _, err = dir.Lstat(name); !os.IsNotExist(err) {
		return errors.New("duplicate clip")
	}
	if err = syscall.Renameat(int(d.Fd()), temp, int(d.Fd()), name); err != nil {
		return err
	}
	return r.refresh(false)
}

func poll(token string) ([]byte, error) {
	c, err := net.DialTimeout("tcp4", "127.0.0.1:18765", time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err = io.WriteString(c, "TOKEN "+token+"\nHISTORY\n"); err != nil {
		return nil, err
	}
	b := bufio.NewReaderSize(c, 128)
	line, err := b.ReadSlice('\n')
	if err != nil {
		return nil, err
	}
	var code, n int
	if _, err = fmt.Sscanf(string(line), "%d %d", &code, &n); err != nil || n < 0 || n > 2<<20 {
		return nil, errors.New("invalid bridge reply")
	}
	buf := make([]byte, n)
	if _, err = io.ReadFull(b, buf); err != nil {
		return nil, err
	}
	if code != 200 {
		if bytes.Contains(buf, []byte("Temperature pause")) {
			return nil, errors.New("cooling")
		}
		return nil, errors.New("capture unavailable")
	}
	return buf, nil
}

func (r *recorder) update(state string, audio bool, fps float64) {
	r.Lock()
	defer r.Unlock()
	if r.state.State != state {
		log.Print("Recorder ", state)
	}
	r.state.State = state
	r.state.Audio = audio
	r.state.FPS = fps
	r.state.Checked = time.Now().UnixMilli()
	if state == "offline" {
		r.state.Items = nil
		r.indexedID = 0
		r.scannedAt = time.Time{}
	}
}
func (r *recorder) run(ctx context.Context) {
	s := stream{emit: r.publish}
	var checked, last time.Time
	wait := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			_ = s.closeClip()
			return
		case <-time.After(wait):
		}
		now := time.Now()
		wait = 300 * time.Millisecond
		if now.Sub(checked) > time.Second {
			checked = now
			_, on := os.Stat(enabled)
			if r.disk() != nil {
				s = stream{emit: r.publish}
				r.mount = ""
				r.update("offline", false, 0)
				wait = 5 * time.Second
				continue
			}
			if r.scanDue(now) {
				if err := r.refresh(on == nil); err != nil {
					r.update("offline", false, 0)
					wait = 5 * time.Second
					continue
				}
			}
			if on != nil || !room() {
				if on != nil {
					_ = s.closeClip()
					r.update("off", false, 0)
				} else {
					r.update("full", false, 0)
				}
				s = stream{emit: r.publish}
				wait = 5 * time.Second
				continue
			}
		}
		data, err := poll(r.token)
		if err == nil {
			err = s.accept(data, time.Now())
		}
		if err != nil {
			state := "paused"
			if err.Error() == "cooling" {
				state = "cooling"
			}
			if err = s.closeClip(); err != nil {
				state = "offline"
			}
			s = stream{emit: r.publish}
			r.update(state, false, 0)
			wait = 5 * time.Second
			continue
		}
		if c := s.current; c != nil {
			v := c.video
			if len(v) > 0 && (len(data) > 0 && bytesContainVideo(data) || last.IsZero()) {
				last = now
			}
			if now.Sub(last) > 4*time.Second {
				_ = s.closeClip()
				s = stream{emit: r.publish}
				r.update("paused", false, 0)
				continue
			}
			audio := len(c.audio) > 0 && v[len(v)-1].at-c.audio[len(c.audio)-1].at < 1800000
			rate := float64(len(v)-1) * 1000000 / float64(max(1, v[len(v)-1].at-v[0].at))
			r.update("recording", audio, rate)
		} else {
			r.update("starting", false, 0)
		}
	}
}
func bytesContainVideo(data []byte) bool {
	for len(data) >= 13 {
		if data[0] != 3 && data[0] != 0 {
			return true
		}
		n := int(binary.BigEndian.Uint32(data[9:]))
		if n > len(data)-13 {
			break
		}
		data = data[13+n:]
	}
	return false
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	if subtle.ConstantTimeCompare([]byte(q.Header.Get("X-History-Key")), []byte(r.secret)) != 1 || (q.Method != "GET" && q.Method != "HEAD") {
		w.WriteHeader(403)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if q.URL.Path == "/api/history" {
		r.RLock()
		snapshot := r.state
		r.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(snapshot)
		return
	}
	name := strings.TrimPrefix(q.URL.Path, "/api/history/")
	it, ok := parse(name)
	if !ok || it.Start+it.Duration <= time.Now().Add(-24*time.Hour).UnixMilli() {
		w.WriteHeader(404)
		return
	}
	r.RLock()
	expectedID := r.indexedID
	allowed := false
	for _, i := range r.state.Items {
		if i.Name == name {
			allowed = true
			break
		}
	}
	r.RUnlock()
	if !allowed {
		w.WriteHeader(404)
		return
	}
	_, id, err := mounted()
	if err != nil || id != expectedID {
		w.WriteHeader(503)
		return
	}
	dir, err := openDisk(id, false)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	defer dir.Close()
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		w.WriteHeader(404)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		w.WriteHeader(404)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	http.ServeContent(w, q, name, st.ModTime(), f)
}
func main() {
	b, err := os.ReadFile("/native/config/camera/private/bridge.token")
	token := strings.TrimSpace(string(b))
	if err != nil || len(token) != 64 {
		log.Fatal("No camera pairing")
	}
	h := hmac.New(sha256.New, []byte(token))
	h.Write([]byte("camera history v1"))
	r := &recorder{token: token, secret: hex.EncodeToString(h.Sum(nil))}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	listener, err := net.Listen("tcp4", "127.0.0.1:18769")
	if err != nil {
		log.Fatal("History port unavailable")
	}
	srv := http.Server{Handler: r, ReadHeaderTimeout: 4 * time.Second, WriteTimeout: 120 * time.Second, MaxHeaderBytes: 8192}
	go func() { _ = srv.Serve(listener); stop() }()
	r.run(ctx)
}
