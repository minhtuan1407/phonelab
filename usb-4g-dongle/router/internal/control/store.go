package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

type Checkpoint struct {
	Config            Config            `json:"config"`
	Profiles          map[string][]byte `json:"profiles"`
	CellularWasActive bool              `json:"cellular_was_active"`
}

type Pending struct {
	ID      string     `json:"id"`
	Before  Checkpoint `json:"before"`
	Desired Config     `json:"desired"`
	Phase   string     `json:"phase,omitempty"`
	BootID  string     `json:"boot_id,omitempty"`
	// Only pre-activation cancellation may verify legacy runtime state without
	// a startup DNS receipt. Persist this distinction if file restore is interrupted.
	RestoreStaged bool `json:"restore_staged,omitempty"`
}

type PendingStore interface {
	Save(Pending) error
	Load() (*Pending, error)
	Clear() error
}

var validID = regexp.MustCompile(`^[0-9a-f]{32}$`)

type FileStore struct{ dir string }

func NewFileStore(dir string) *FileStore { return &FileStore{dir: dir} }
func (s *FileStore) path() string        { return filepath.Join(s.dir, "pending.json") }

func syncDirectory(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// WritePrivate preserves the old target until a complete, fsynced replacement
// is ready. An error after rename still means the caller must recover its
// checkpoint, because directory durability has not been established.
func WritePrivate(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".ufi-write-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = f.Chmod(0600); err != nil {
		return err
	}
	n, err := f.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func (s *FileStore) Save(p Pending) error {
	if !validID.MatchString(p.ID) {
		return errors.New("invalid_checkpoint")
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if len(data) > 131072 {
		return errors.New("checkpoint_too_large")
	}
	if err = os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	if err = os.Chmod(s.dir, 0700); err != nil {
		return err
	}
	return WritePrivate(s.path(), append(data, '\n'))
}

func (s *FileStore) Load() (*Pending, error) {
	info, err := os.Lstat(s.path())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 131073 {
		return nil, errors.New("invalid_checkpoint")
	}
	f, err := os.Open(s.path())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 131074))
	if err != nil {
		return nil, err
	}
	if len(data) > 131073 {
		return nil, errors.New("invalid_checkpoint")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var p Pending
	if err = d.Decode(&p); err != nil {
		return nil, errors.New("invalid_checkpoint")
	}
	if d.Decode(new(any)) != io.EOF || !validID.MatchString(p.ID) || p.Before.Config.Validate() != nil || p.Desired.Validate() != nil {
		return nil, errors.New("invalid_checkpoint")
	}
	if p.Phase != "" || p.BootID != "" {
		if !uuidPattern.MatchString(p.BootID) || p.Phase != "staging" && p.Phase != "activate" && p.Phase != "confirm" && p.Phase != "restore" {
			return nil, errors.New("invalid_checkpoint")
		}
	}
	return &p, nil
}

func (s *FileStore) Clear() error {
	err := os.Remove(s.path())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return syncDirectory(s.dir)
}
