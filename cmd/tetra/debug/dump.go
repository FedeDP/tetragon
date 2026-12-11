// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Tetragon

package debug

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/cilium/ebpf"
	"github.com/spf13/cobra"

	"github.com/cilium/tetragon/cmd/tetra/common"
	"github.com/cilium/tetragon/pkg/bpf"
	"github.com/cilium/tetragon/pkg/bugtool"
	"github.com/cilium/tetragon/pkg/defaults"
	"github.com/cilium/tetragon/pkg/dump"
	"github.com/cilium/tetragon/pkg/errmetrics"
	"github.com/cilium/tetragon/pkg/logger"
	"github.com/cilium/tetragon/pkg/logger/logfields"
	"github.com/cilium/tetragon/pkg/policyfilter"
	"github.com/cilium/tetragon/pkg/sensors/base"
	"github.com/cilium/tetragon/pkg/sensors/exec/execvemap"
)

// NewDumpAlias return a hidden alias of the dump subcommand, dump used to be a
// top level commands and was moved under debug, this avoids a breaking change.
func NewDumpAlias() *cobra.Command {
	legacyDump := NewDumpCommand()
	legacyDump.Hidden = true
	return legacyDump
}

func NewDumpCommand() *cobra.Command {
	ret := &cobra.Command{
		Use:          "dump",
		Short:        "Dump information from tetragon maps and caches",
		SilenceUsage: true,
	}

	ret.AddCommand(
		execveMapCmd(),
		policyfilterCmd(),
		processCacheCmd(),
		bpfErrMetricsCmd(),
	)

	return ret
}

func execveMapCmd() *cobra.Command {
	var mapFname, procFS string

	ret := &cobra.Command{
		Use:   "execve",
		Short: "dump execve map",
		Long: `Dump the execve map.

When the execve map is a task storage map, it can't be iterated: the entries
of the running processes are looked up instead, through the execve_map_access
program of the agent, which must be running.`,
		Args: cobra.ExactArgs(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return dumpExecveMap(cmd, mapFname, procFS)
		},
	}

	flags := ret.Flags()
	flags.StringVar(&mapFname, "map-fname", "", "execve map filename (default: the pinned execve map in use, in the map directory of the agent)")
	flags.StringVar(&procFS, "procfs", "", "host procfs, to list the processes of a task storage execve map (default: the procfs of the agent, /proc if unknown)")

	return ret
}

func policyfilterCmd() *cobra.Command {
	mapFname := filepath.Join(defaults.DefaultMapRoot, defaults.DefaultMapPrefix, policyfilter.MapName)

	ret := &cobra.Command{
		Use:   "policyfilter",
		Short: "dump policyfilter state",
		Args:  cobra.ExactArgs(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return PolicyfilterState(cmd, mapFname)
		},
	}

	flags := ret.Flags()
	flags.StringVar(&mapFname, "map-fname", mapFname, "policyfilter map filename")

	return ret
}

// agentInitInfo returns the init info saved by the agent, or nil if it's not
// available, e.g. when tetra doesn't run alongside the agent.
func agentInitInfo() *bugtool.InitInfo {
	if _, err := os.Stat(defaults.InitInfoFile); err != nil {
		return nil
	}
	info, err := bugtool.LoadInitInfo()
	if err != nil {
		return nil
	}
	return info
}

// execveMapPin returns the pin of the execve map in use under the agent map
// directory: the task storage one if it exists, the hash one otherwise. tetra
// doesn't run in the agent, so it can't know the mode from the base sensor
// setup.
func execveMapPin(info *bugtool.InitInfo) string {
	dir := filepath.Join(defaults.DefaultMapRoot, defaults.DefaultMapPrefix)
	if info != nil && info.MapDir != "" {
		dir = info.MapDir
	}
	tsPin := filepath.Join(dir, execvemap.TaskStorageMapName)
	if _, err := os.Stat(tsPin); err == nil {
		return tsPin
	}
	return filepath.Join(dir, execvemap.HashMapName)
}

// agentProcFS returns the procfs the agent reads the host processes from, or
// /proc if it's not known.
func agentProcFS(info *bugtool.InitInfo) string {
	if info != nil && info.ProcFS != "" {
		return info.ProcFS
	}
	return "/proc"
}

func dumpExecveMap(cmd *cobra.Command, fname, procFS string) error {
	info := agentInitInfo()
	if fname == "" {
		fname = execveMapPin(info)
	}
	m, err := ebpf.LoadPinnedMap(fname, &ebpf.LoadPinOptions{
		ReadOnly: true,
	})
	if err != nil {
		return fmt.Errorf("failed to open execve map: %w", err)
	}
	defer m.Close()

	// The task storage map entries are looked up by the execve_map_access
	// program, pinned in the same bpf directory as the map.
	var prog *ebpf.Program
	if m.Type() == ebpf.TaskStorage {
		if procFS == "" {
			procFS = agentProcFS(info)
		}
		pin := base.ExecveMapAccessPin(filepath.Dir(fname))
		prog, err = ebpf.LoadPinnedProgram(pin, nil)
		if err != nil {
			return fmt.Errorf("failed to open the execve_map_access program, is tetragon running? %w", err)
		}
		defer prog.Close()
	}

	data := make(map[execvemap.ExecveKey]execvemap.ExecveValue)
	err = execvemap.ForEach(m, prog, procFS, func(pid uint32, v *execvemap.ExecveValue) {
		data[execvemap.ExecveKey{Pid: pid}] = *v
	})
	if err != nil {
		return fmt.Errorf("error reading execve map: %w", err)
	}

	if len(data) == 0 {
		cmd.Print("(empty)")
		return nil
	}

	for k, v := range data {
		cmd.Printf("%d %+v\n", k, v)
	}
	return nil
}

func processCacheCmd() *cobra.Command {
	skipZeroRefcnt := false
	excludeExecveMapProcesses := false

	ret := &cobra.Command{
		Use: "processcache",
		// this is for legacy compatibility reason
		Aliases: []string{"processCache"},
		Short:   "dump process cache",
		Args:    cobra.ExactArgs(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := common.NewClientWithDefaultContextAndAddress()
			if err != nil {
				return fmt.Errorf("failed to create a gRPC client: %w", err)
			}

			processes, err := dump.GetProcessCacheForDump(c.Ctx, c.Client, common.MaxRecvMsgSize, skipZeroRefcnt, excludeExecveMapProcesses)
			if err != nil {
				return fmt.Errorf("process cache dump failed: %w", err)
			}

			for _, p := range processes {
				if s, err := p.MarshalJSON(); err == nil {
					cmd.Println(string(s))
				} else {
					logger.GetLogger().Error("failed to marshal process", "process", p, logfields.Error, err)
				}
			}

			return nil
		},
	}

	flags := ret.Flags()
	flags.BoolVar(&skipZeroRefcnt, "skip-zero-refcnt", skipZeroRefcnt, "skip entries with zero refcnt")
	flags.BoolVar(&excludeExecveMapProcesses, "exclude-execve-map-processes", excludeExecveMapProcesses, "exclude processes that also exist in the execve_map")

	return ret
}

func PolicyfilterState(cmd *cobra.Command, fname string) error {
	m, err := policyfilter.OpenMap(fname)
	if err != nil {
		return fmt.Errorf("failed to open policyfilter map: %w", err)
	}
	defer m.Close()

	data, err := m.Dump()
	if err != nil {
		return fmt.Errorf("failed to dump policyfilter map: %w", err)
	}

	cmd.Println("--- PolicyID to CgroupIDs mapping ---")

	if len(data.Policy) == 0 {
		cmd.Println("(empty)")
	}

	for polId, cgIDs := range data.Policy {
		ids := make([]string, 0, len(cgIDs))
		for id := range cgIDs {
			ids = append(ids, strconv.FormatUint(uint64(id), 10))
		}
		cmd.Printf("%d: %s\n", polId, strings.Join(ids, ","))
	}

	if data.Cgroup != nil {
		cmd.Println("--- CgroupID to PolicyIDs mapping ---")

		if len(data.Cgroup) == 0 {
			cmd.Println("(empty)")
		}

		for cgIDs, polIds := range data.Cgroup {
			ids := make([]string, 0, len(polIds))
			for id := range polIds {
				ids = append(ids, strconv.FormatUint(uint64(id), 10))
			}
			cmd.Printf("%d: %s\n", cgIDs, strings.Join(ids, ","))
		}
	}
	return nil
}

func bpfErrMetricsCmd() *cobra.Command {
	mapFname := bpf.MapPath(errmetrics.MapName)
	var output string

	ret := &cobra.Command{
		Use:   "errmetrics",
		Short: "dump BPF error metrics",
		Args:  cobra.ExactArgs(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return ErrMetrics(mapFname, cmd.OutOrStdout(), output)
		},
	}

	flags := ret.Flags()
	flags.StringVar(&mapFname, "map-fname", mapFname, "policyfilter map filename")
	flags.StringVarP(&output, "output", "o", "tab", "Output format. One of tab or json.")

	return ret
}

func ErrMetrics(fname string, out io.Writer, output string) error {
	m, err := errmetrics.OpenMap(fname)
	if err != nil {
		return fmt.Errorf("failed to open errmetrics map: %w", err)
	}
	defer m.Close()

	ret, err := m.Dump()
	if err != nil {
		return fmt.Errorf("failed to dump errmetrics map: %w", err)
	}

	switch output {
	case "json":
		jsonOut, err := json.Marshal(ret)
		if err != nil {
			return fmt.Errorf("failed to marshal output to JSON: %w", err)
		}
		out.Write(jsonOut)
	case "tab":
		w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "Location\tError\tCount")
		for _, entry := range ret {
			location := fmt.Sprintf("%s:%d", entry.FileName, entry.LineNumber)
			if entry.HelperFunc != "" {
				location = entry.HelperFunc + "@" + location
			}
			fmt.Fprintf(w, "%s\t%s(%d)\t%d\n", location, entry.ErrorName, entry.Error, entry.Count)
		}
		w.Flush()
	default:
		return fmt.Errorf("unknown output format: %s", output)
	}

	return nil
}
