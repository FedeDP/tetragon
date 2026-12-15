// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Tetragon

package base

import (
	"path/filepath"

	"github.com/cilium/tetragon/pkg/sensors"
)

// ExecveMapAccessPin returns the pin of the execve_map_access program under
// bpfDir, for the users that don't run in the agent. The program is only loaded
// when ExecveMapTaskStorage() is true.
//
// The base sensor has no owning policy, so its programs are pinned under its
// name, see sensors.Sensor.createDirs().
func ExecveMapAccessPin(bpfDir string) string {
	return filepath.Join(bpfDir, sensors.BaseSensorName, ExecveMapAccess.PinName, "prog")
}
