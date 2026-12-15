// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Tetragon

package execvemap

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/cilium/ebpf"
	"golang.org/x/sys/unix"
)

// Operations of the execve_map_access program, see bpf_execve_map_access.c.
const (
	accessLookup = 0
	accessUpdate = 1
)

// accessCtx is struct execve_map_access, the value comes first.
type accessCtx struct {
	Value ExecveValue
	Op    uint32
	Pid   uint32
}

// accessProgram returns the execve_map_access program, see
// RegisterAccessProgramAtInit.
var accessProgram = func() *ebpf.Program { return nil }

// RegisterAccessProgramAtInit registers fn to return the loaded
// execve_map_access program, used to access a task storage execve_map.
//
// It must only be called at init time.
func RegisterAccessProgramAtInit(fn func() *ebpf.Program) {
	accessProgram = fn
}

func access(prog *ebpf.Program, op, pid uint32, v *ExecveValue) error {
	if prog == nil {
		prog = accessProgram()
	}
	if prog == nil {
		return errors.New("execve_map access program is not loaded")
	}

	ctx := accessCtx{Value: *v, Op: op, Pid: pid}
	ret, err := prog.Run(&ebpf.RunOptions{Context: &ctx, ContextOut: &ctx})
	if err != nil {
		return fmt.Errorf("running execve_map access program: %w", err)
	}
	switch errno := unix.Errno(-int32(ret)); errno {
	case 0:
	case unix.ENOENT, unix.ESRCH:
		return fmt.Errorf("pid %d: %w", pid, ebpf.ErrKeyNotExist)
	default:
		return fmt.Errorf("pid %d: %w", pid, errno)
	}

	if op == accessLookup {
		*v = ctx.Value
	}
	return nil
}

// Lookup looks up the entry of pid in m, the execve_map.
//
// A task storage execve_map is keyed by pidfd rather than by pid, and pidfds
// are bound to the pid namespace of tetragon, which usually is not the host
// one. Its entries are accessed by the execve_map_access program instead.
func Lookup(m *ebpf.Map, pid uint32, v *ExecveValue) error {
	if m.Type() != ebpf.TaskStorage {
		return m.Lookup(&ExecveKey{Pid: pid}, v)
	}
	return access(nil, accessLookup, pid, v)
}

// Put sets the entry of pid in m, the execve_map, see Lookup.
func Put(m *ebpf.Map, pid uint32, v *ExecveValue) error {
	if m.Type() != ebpf.TaskStorage {
		return m.Put(&ExecveKey{Pid: pid}, v)
	}
	return access(nil, accessUpdate, pid, v)
}

// ForEach calls fn for each entry of m, the execve_map.
//
// A task storage execve_map can't be iterated, so the entries of the processes
// in procPath are looked up instead, along with the one of the idle tasks (pid
// 0), as a hash execve_map holds. procPath must be a procfs of the initial pid
// namespace, the one of the execve_map pids. The lookups are done by prog, the
// execve_map_access program, or by the registered one if prog is nil, see
// RegisterAccessProgramAtInit. The processes with no entry are skipped.
func ForEach(m *ebpf.Map, prog *ebpf.Program, procPath string, fn func(pid uint32, v *ExecveValue)) error {
	var v ExecveValue

	if m.Type() != ebpf.TaskStorage {
		var k ExecveKey

		iter := m.Iterate()
		for iter.Next(&k, &v) {
			fn(k.Pid, &v)
		}
		return iter.Err()
	}

	entries, err := os.ReadDir(procPath)
	if err != nil {
		return fmt.Errorf("listing the processes in %s: %w", procPath, err)
	}
	pids := []uint32{0}
	for _, e := range entries {
		if pid, err := strconv.ParseUint(e.Name(), 10, 32); err == nil {
			pids = append(pids, uint32(pid))
		}
	}
	for _, pid := range pids {
		err := access(prog, accessLookup, pid, &v)
		if errors.Is(err, ebpf.ErrKeyNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		fn(pid, &v)
	}
	return nil
}
