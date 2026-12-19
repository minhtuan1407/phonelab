package control

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// This boundary models the profile preference and runtime state separately.
// An already-connected bearer must not hide a stale autoconnect preference.
type persistentCellRunner struct {
	active, enabled, failSave bool
	changes                   int
}

func (r *persistentCellRunner) Run(_ context.Context, executable string, args ...string) ([]byte, error) {
	if executable != "/usr/bin/nmcli" {
		return nil, errors.New("unexpected executable")
	}
	switch strings.Join(args, " ") {
	case "connection modify id ufi-cellular connection.autoconnect yes":
		if r.failSave {
			return nil, errors.New("save failed")
		}
		r.enabled = true
	case "connection modify id ufi-cellular connection.autoconnect no":
		if r.failSave {
			return nil, errors.New("save failed")
		}
		r.enabled = false
	case "-g connection.id,connection.autoconnect connection show id ufi-cellular":
		value := "no"
		if r.enabled {
			value = "yes"
		}
		return []byte(cellID + "\n" + value + "\n"), nil
	case "-t -f NAME connection show --active":
		if r.active {
			return []byte(cellID + "\n"), nil
		}
		return nil, nil
	case "-w 25 connection up ufi-cellular":
		r.active = true
		r.changes++
	case "-w 25 connection down ufi-cellular":
		r.active = false
		r.changes++
	default:
		return nil, errors.New("unexpected nmcli command")
	}
	return nil, nil
}

func TestDataConnectionSavesPreferenceWhenRuntimeAlreadyMatches(t *testing.T) {
	for _, want := range []bool{true, false} {
		runner := &persistentCellRunner{active: want, enabled: !want}
		service := &Service{options: ServiceOptions{Runner: runner}}
		if err := service.dataConnection(context.Background(), want); err != nil {
			t.Fatal(err)
		}
		if runner.enabled != want || runner.active != want || runner.changes != 0 {
			t.Fatalf("wanted saved/runtime %v without bearer change, got %+v", want, runner)
		}
	}
}

func TestDataConnectionChangesRuntimeAndSavedPreference(t *testing.T) {
	for _, want := range []bool{true, false} {
		runner := &persistentCellRunner{active: !want, enabled: !want}
		service := &Service{options: ServiceOptions{Runner: runner}}
		if err := service.dataConnection(context.Background(), want); err != nil {
			t.Fatal(err)
		}
		if runner.enabled != want || runner.active != want || runner.changes != 1 {
			t.Fatalf("wanted saved/runtime %v and one bearer change, got %+v", want, runner)
		}
	}
}

func TestDataConnectionDoesNotChangeBearerAfterSaveFailure(t *testing.T) {
	runner := &persistentCellRunner{active: true, enabled: true, failSave: true}
	service := &Service{options: ServiceOptions{Runner: runner}}
	if err := service.dataConnection(context.Background(), false); err == nil {
		t.Fatal("expected persistence failure")
	}
	if !runner.active || runner.changes != 0 {
		t.Fatal("bearer changed despite failed preference save")
	}
}
