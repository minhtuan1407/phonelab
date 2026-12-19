package control

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type persistentCellCommands struct {
	calls                []call
	result               string
	failModify, failRead bool
}

func (r *persistentCellCommands) Run(_ context.Context, program string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, call{program, args})
	if len(r.calls) == 1 {
		if r.failModify {
			return nil, errors.New("failed")
		}
		return nil, nil
	}
	if r.failRead {
		return nil, errors.New("failed")
	}
	return []byte(r.result), nil
}

func TestPersistCellularAutoconnectWritesOwnedProfileAndRequiresReadback(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		value := "no"
		if enabled {
			value = "yes"
		}
		r := &persistentCellCommands{result: "ufi-cellular\n" + value + "\n"}
		if err := PersistCellularAutoconnect(context.Background(), r, enabled); err != nil {
			t.Fatal(err)
		}
		want := []call{{"/usr/bin/nmcli", []string{"connection", "modify", "id", "ufi-cellular", "connection.autoconnect", value}}, {"/usr/bin/nmcli", []string{"-g", "connection.id,connection.autoconnect", "connection", "show", "id", "ufi-cellular"}}}
		if !reflect.DeepEqual(r.calls, want) {
			t.Fatalf("unexpected commands: %#v", r.calls)
		}
	}
	for _, r := range []*persistentCellCommands{{failModify: true}, {failRead: true}, {result: "ufi-cellular\nno\n"}, {result: "ufi-cellular\n--\n"}, {result: "other\nyes\n"}, {result: "ufi-cellular\nyes\nextra\n"}} {
		if err := PersistCellularAutoconnect(context.Background(), r, true); err == nil {
			t.Fatal("unverified persistent switch reported success")
		}
		if r.failModify && len(r.calls) != 1 {
			t.Fatal("readback continued after rejected modification")
		}
	}
}
