// Command cloud-init is Lunar Linux's cloud-init compatible first-boot agent.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
	"github.com/lunar-linux/lunar-cloud-init/internal/installer"
	"github.com/lunar-linux/lunar-cloud-init/internal/logx"
	"github.com/lunar-linux/lunar-cloud-init/internal/modules"
	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
	"github.com/lunar-linux/lunar-cloud-init/internal/stages"
	"github.com/lunar-linux/lunar-cloud-init/internal/state"
	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

var version = "dev"

const usage = `usage: cloud-init [--root DIR] COMMAND [options]

commands:
  init [--local]            run the local (--local) or network boot stage
  modules --mode final      run the final boot stage
  status [--wait] [--long] [--format json]
                            show whether cloud-init has finished
  clean [--logs] [--seed] [--machine-id] [--reboot]
                            remove state so the next boot runs as a new instance
  query KEY | --all         show instance data (instance-id, local-hostname,
                            datasource, ds, userdata)
  version                   print the version

Lunar extensions:
  installer-plan --out DIR [--seed DIR] [--sys DIR] [--cmdline FILE]
                            validate the seed's autoinstall: section and write
                            an install plan for the Lunar installer (exit 0 plan
                            written, 1 invalid, 2 no seed or no autoinstall:)
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	rootDir := "/"
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch {
		case args[0] == "--root" && len(args) > 1:
			rootDir, args = args[1], args[2:]
		case strings.HasPrefix(args[0], "--root="):
			rootDir, args = strings.TrimPrefix(args[0], "--root="), args[1:]
		case args[0] == "--version" || args[0] == "-v":
			fmt.Fprintf(stdout, "cloud-init %s (lunar-cloud-init)\n", version)
			return 0
		case args[0] == "-h" || args[0] == "--help":
			fmt.Fprint(stdout, usage)
			return 0
		default:
			fmt.Fprintf(stderr, "unknown option %s\n%s", args[0], usage)
			return 2
		}
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	root := sysroot.New(rootDir)
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "init":
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(stderr)
		local := fs.Bool("local", false, "run the local stage")
		if fs.Parse(rest) != nil {
			return 2
		}
		stage := modules.Network
		if *local {
			stage = modules.Local
		}
		return runStage(root, stage, stderr)
	case "modules":
		fs := flag.NewFlagSet("modules", flag.ContinueOnError)
		fs.SetOutput(stderr)
		mode := fs.String("mode", "config", "config or final")
		if fs.Parse(rest) != nil {
			return 2
		}
		switch *mode {
		case "final":
			return runStage(root, modules.Final, stderr)
		case "config":
			return 0 // config modules run as part of "init" on Lunar
		default:
			fmt.Fprintf(stderr, "unknown mode %q\n", *mode)
			return 2
		}
	case "status":
		return cmdStatus(root, rest, stdout, stderr)
	case "clean":
		return cmdClean(root, rest, stdout, stderr)
	case "query":
		return cmdQuery(root, rest, stdout, stderr)
	case "installer-plan":
		return cmdInstallerPlan(root, rest, stderr)
	case "version":
		fmt.Fprintf(stdout, "cloud-init %s (lunar-cloud-init)\n", version)
		return 0
	case "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s", cmd, usage)
		return 2
	}
}

func runStage(root *sysroot.Root, stage modules.Stage, console io.Writer) int {
	log := logx.Open(root, console)
	defer log.Close()
	log.Infof("cloud-init %s: %s stage starting", version, stage)
	code := stages.Run(context.Background(), stages.Options{
		Root: root, Runner: runner.Exec{}, Log: log, Version: version,
	}, stage)
	log.Infof("%s stage finished (exit %d)", stage, code)
	return code
}

type statusReport struct {
	Status            string              `json:"status"`
	ExtendedStatus    string              `json:"extended_status"`
	Datasource        string              `json:"datasource"`
	Errors            []string            `json:"errors"`
	RecoverableErrors map[string][]string `json:"recoverable_errors"`
	LastUpdate        string              `json:"last_update,omitempty"`
}

// computeStatus derives the overall status and the exit code.
func computeStatus(root *sysroot.Root) (statusReport, int) {
	st := state.State{Root: root}
	r := statusReport{Errors: []string{}, RecoverableErrors: map[string][]string{}}
	if !root.Exists(state.RunDir + "/status.json") {
		if stages.Disabled(root) {
			r.Status, r.ExtendedStatus = "disabled", "disabled"
			return r, 0
		}
		r.Status, r.ExtendedStatus = "not started", "not started"
		return r, 0
	}
	status := st.ReadStatus()
	if status.V1.Datasource != nil {
		r.Datasource = *status.V1.Datasource
	}
	for _, k := range state.AllStages {
		res := status.V1.Stages[k]
		r.Errors = append(r.Errors, res.Errors...)
		for lvl, msgs := range res.RecoverableErrors {
			r.RecoverableErrors[lvl] = append(r.RecoverableErrors[lvl], msgs...)
		}
	}
	if status.V1.Disabled {
		r.Status, r.ExtendedStatus = "disabled", "disabled"
		if len(r.Errors) > 0 {
			r.Status, r.ExtendedStatus = "error", "error - disabled"
			return r, 1
		}
		return r, 0
	}
	final := status.V1.Stages[state.StageFinal]
	if status.V1.Stage != nil || final.Finished == nil {
		r.Status, r.ExtendedStatus = "running", "running"
		if len(r.Errors) > 0 {
			r.ExtendedStatus = "degraded running"
		}
		return r, 0
	}
	switch {
	case len(r.Errors) > 0:
		r.Status, r.ExtendedStatus = "error", "error - done"
		return r, 1
	case len(r.RecoverableErrors) > 0:
		r.Status, r.ExtendedStatus = "done", "degraded done"
		return r, 2
	default:
		r.Status, r.ExtendedStatus = "done", "done"
		return r, 0
	}
}

func cmdStatus(root *sysroot.Root, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	wait := fs.Bool("wait", false, "block until cloud-init has finished")
	fs.BoolVar(wait, "w", false, "same as --wait")
	long := fs.Bool("long", false, "show details")
	fs.BoolVar(long, "l", false, "same as --long")
	format := fs.String("format", "tabular", "tabular, json or yaml")
	if fs.Parse(args) != nil {
		return 2
	}
	r, code := computeStatus(root)
	for *wait && (r.Status == "running" || r.Status == "not started") {
		time.Sleep(250 * time.Millisecond)
		r, code = computeStatus(root)
	}
	switch *format {
	case "json":
		b, _ := json.MarshalIndent(r, "", "  ")
		fmt.Fprintln(stdout, string(b))
		return code
	case "tabular":
	default:
		fmt.Fprintf(stderr, "unsupported format %q\n", *format)
		return 2
	}
	fmt.Fprintf(stdout, "status: %s\n", r.Status)
	if *long {
		fmt.Fprintf(stdout, "extended_status: %s\n", r.ExtendedStatus)
		if r.Datasource != "" {
			fmt.Fprintf(stdout, "detail: %s\n", r.Datasource)
		}
		fmt.Fprintln(stdout, "errors:")
		for _, e := range r.Errors {
			fmt.Fprintf(stdout, "\t- %s\n", e)
		}
		fmt.Fprintln(stdout, "recoverable_errors:")
		levels := make([]string, 0, len(r.RecoverableErrors))
		for l := range r.RecoverableErrors {
			levels = append(levels, l)
		}
		sort.Strings(levels)
		for _, l := range levels {
			fmt.Fprintf(stdout, "%s:\n", l)
			for _, e := range r.RecoverableErrors[l] {
				fmt.Fprintf(stdout, "\t- %s\n", e)
			}
		}
	}
	return code
}

func cmdClean(root *sysroot.Root, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("clean", flag.ContinueOnError)
	fs.SetOutput(stderr)
	logs := fs.Bool("logs", false, "remove the log files")
	fs.BoolVar(logs, "l", false, "same as --logs")
	seed := fs.Bool("seed", false, "also remove /var/lib/cloud/seed")
	fs.BoolVar(seed, "s", false, "same as --seed")
	machineID := fs.Bool("machine-id", false, "reset /etc/machine-id so a new one is generated")
	reboot := fs.Bool("reboot", false, "reboot afterwards")
	fs.BoolVar(reboot, "r", false, "same as --reboot")
	if fs.Parse(args) != nil {
		return 2
	}
	if root.IsHost() && os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "cloud-init clean must be run as root")
		return 1
	}
	entries, _ := root.Glob(state.CloudDir + "/*")
	for _, e := range entries {
		if path.Base(e) == "seed" && !*seed {
			continue
		}
		if err := root.RemoveAll(e); err != nil {
			fmt.Fprintf(stderr, "removing %s: %v\n", e, err)
			return 1
		}
	}
	runEntries, _ := root.Glob(state.RunDir + "/*")
	for _, e := range runEntries {
		root.RemoveAll(e)
	}
	if *logs {
		root.Remove(logx.LogFile)
		root.Remove(logx.OutputFile)
	}
	if *machineID {
		if err := root.WriteFile("/etc/machine-id", []byte("uninitialized\n"), 0o444); err != nil {
			fmt.Fprintf(stderr, "resetting /etc/machine-id: %v\n", err)
			return 1
		}
	}
	if *reboot && root.IsHost() {
		if _, err := (runner.Exec{}).Run(context.Background(), runner.Cmd{Name: "systemctl", Args: []string{"reboot"}}); err != nil {
			fmt.Fprintf(stderr, "reboot: %v\n", err)
			return 1
		}
	}
	return 0
}

func cmdQuery(root *sysroot.Root, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	fs.SetOutput(stderr)
	all := fs.Bool("all", false, "show all instance data")
	fs.BoolVar(all, "a", false, "same as --all")
	if fs.Parse(args) != nil {
		return 2
	}
	b, err := root.ReadFile(state.RunDir + "/instance-data.json")
	if err != nil {
		fmt.Fprintln(stderr, "no instance data: cloud-init has not found a datasource")
		return 1
	}
	if *all {
		stdout.Write(b)
		return 0
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var doc struct {
		V1 map[string]any `json:"v1"`
		DS map[string]any `json:"ds"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		fmt.Fprintf(stderr, "instance-data.json: %v\n", err)
		return 1
	}
	key := strings.TrimPrefix(fs.Arg(0), "v1.")
	key = strings.ReplaceAll(key, "-", "_")
	switch key {
	case "userdata", "user_data":
		if root.IsHost() && os.Geteuid() != 0 {
			fmt.Fprintln(stderr, "user-data can only be read by root")
			return 1
		}
		iid := (state.State{Root: root}).CurrentInstanceID()
		ud, err := root.ReadFile(path.Join(state.InstanceDir(iid), "user-data.txt"))
		if err != nil {
			fmt.Fprintf(stderr, "user-data: %v\n", err)
			return 1
		}
		stdout.Write(ud)
		return 0
	case "ds":
		out, _ := json.MarshalIndent(doc.DS, "", " ")
		fmt.Fprintln(stdout, string(out))
		return 0
	}
	v, ok := doc.V1[key]
	if !ok {
		fmt.Fprintf(stderr, "unknown key %q\n", fs.Arg(0))
		return 1
	}
	if s, isStr := config.AsString(v); isStr {
		fmt.Fprintln(stdout, s)
	} else {
		out, _ := json.Marshal(v)
		fmt.Fprintln(stdout, string(out))
	}
	return 0
}

func cmdInstallerPlan(root *sysroot.Root, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("installer-plan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "directory to write the plan to (required)")
	seed := fs.String("seed", "", "read the seed from this directory instead of looking for one")
	sys := fs.String("sys", "", "sysfs mount point (default /sys)")
	cmdline := fs.String("cmdline", "", "kernel command line file (default /proc/cmdline)")
	if fs.Parse(args) != nil {
		return installer.ExitInvalid
	}
	if *out == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: cloud-init installer-plan --out DIR [--seed DIR] [--sys DIR] [--cmdline FILE]")
		return installer.ExitInvalid
	}
	return installer.Run(context.Background(), installer.Options{
		Root: root, Runner: runner.Exec{}, Out: *out, SeedDir: *seed,
		Sys: *sys, CmdlineFile: *cmdline, Version: version, Stderr: stderr,
	})
}
