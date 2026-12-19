package control

import (
	"context"
	"errors"
)

// PersistCellularAutoconnect changes only the owned cellular profile. The
// caller controls the live data connection after the saved value is verified.
func PersistCellularAutoconnect(ctx context.Context, runner Commander, enabled bool) error {
	value := "no"
	if enabled {
		value = "yes"
	}
	if _, err := runner.Run(ctx, "/usr/bin/nmcli", "connection", "modify", "id", cellID, "connection.autoconnect", value); err != nil {
		return errors.New("cellular_control_failed")
	}
	data, err := runner.Run(ctx, "/usr/bin/nmcli", "-g", "connection.id,connection.autoconnect", "connection", "show", "id", cellID)
	if err != nil {
		return errors.New("cellular_control_failed")
	}
	fields, err := cliValues(data, 2)
	if err != nil || fields[0] != cellID || fields[1] != value {
		return errors.New("cellular_control_failed")
	}
	return nil
}
