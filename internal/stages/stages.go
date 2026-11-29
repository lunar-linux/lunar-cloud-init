// Package stages runs the local, network and final boot stages.
package stages

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/lunar-linux/lunar-cloud-init/internal/config"
	"github.com/lunar-linux/lunar-cloud-init/internal/datasource"
	"github.com/lunar-linux/lunar-cloud-init/internal/logx"
	"github.com/lunar-linux/lunar-cloud-init/internal/modules"
	"github.com/lunar-linux/lunar-cloud-init/internal/runner"
	"github.com/lunar-linux/lunar-cloud-init/internal/state"
	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

const newInstanceFlag = state.RunDir + "/new-instance"

// Options configures a stage run.
type Options struct {
	Root    *sysroot.Root
	Runner  runner.Runner
	Log     *logx.Logger
	Version string
	// Chown overrides file ownership changes (tests).
	Chown func(path string, uid, gid int) error
}

func stageKey(s modules.Stage) string {
	return [...]string{state.StageLocal, state.StageNetwork, state.StageFinal}[s]
}

// Disabled reports whether cloud-init is disabled by file or kernel command line.
func Disabled(root *sysroot.Root) bool {
	if root.Exists(state.DisabledFile) {
		return true
	}
	return datasource.ParseCmdline(root.ReadString(datasource.CmdlineFile)).Disabled
}

// Run runs one stage and returns the process exit code (0 ok, 1 errors).
func Run(ctx context.Context, o Options, stage modules.Stage) int {
	st := state.State{Root: o.Root}
	status := st.ReadStatus()
	key := stageKey(stage)

	if stage == modules.Local {
		status = state.FreshStatus() // a new boot starts a new status
		o.Root.Remove(state.EnabledFile)
		o.Root.Remove(newInstanceFlag)
		if Disabled(o.Root) {
			o.Log.Infof("cloud-init is disabled")
			status.V1.Disabled = true
			st.WriteStatus(status)
			return 0
		}
	} else if !o.Root.Exists(state.EnabledFile) {
		o.Log.Infof("no datasource was found in the local stage; nothing to do")
		return 0
	}

	res := status.V1.Stages[key]
	res.Start, res.Finished = state.Now(), nil
	res.Errors, res.RecoverableErrors = []string{}, map[string][]string{}
	status.V1.Stage = &key
	st.WriteStatus(status)

	errs, seed, ok := runStage(ctx, o, st, stage)
	warns := o.Log.Warnings
	res.Errors = append(res.Errors, errs...)
	if len(warns) > 0 {
		res.RecoverableErrors["WARNING"] = append([]string{}, warns...)
	}
	res.Finished = state.Now()
	status.V1.Stage = nil
	if seed != nil {
		src := "DataSourceNoCloud " + seed.Source
		status.V1.Datasource = &src
	}
	if !ok {
		status.V1.Disabled = true
	}
	st.WriteStatus(status)

	if stage == modules.Final && ok {
		writeResult(st, status)
	}
	if len(res.Errors) > 0 {
		return 1
	}
	return 0
}

// runStage does the work; ok=false means no datasource (cloud-init inactive).
func runStage(ctx context.Context, o Options, st state.State, stage modules.Stage) (errs []string, seed *datasource.Seed, ok bool) {
	fail := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		o.Log.Errorf("%s", msg)
		errs = append(errs, msg)
	}
	var newInstance bool
	if stage == modules.Local {
		d := &datasource.Detector{Root: o.Root, Runner: o.Runner, Log: o.Log}
		s, err := d.Detect(ctx)
		if err != nil {
			fail("looking for a NoCloud seed: %v", err)
			return errs, nil, false
		}
		if s == nil {
			o.Log.Infof("no NoCloud seed found; cloud-init stays inactive")
			return nil, nil, false
		}
		seed = s
		newInstance, err = st.Begin(s.InstanceID)
		if err != nil {
			fail("recording instance %s: %v", s.InstanceID, err)
			return errs, seed, true
		}
		if err := saveSeed(o.Root, s); err != nil {
			fail("saving the seed: %v", err)
		}
		if newInstance {
			o.Root.WriteFile(newInstanceFlag, []byte(s.InstanceID+"\n"), 0o644)
		}
		o.Root.WriteFile(state.EnabledFile, []byte(s.Source+"\n"), 0o644)
		o.Log.Consolef("found %s, instance-id %s%s", s.Source, s.InstanceID, map[bool]string{true: " (new instance)", false: ""}[newInstance])
	} else {
		iid := st.CurrentInstanceID()
		s, err := loadSeed(o.Root, iid)
		if err != nil {
			fail("reading the saved seed of instance %s: %v", iid, err)
			return errs, nil, true
		}
		seed = s
		newInstance = o.Root.Exists(newInstanceFlag)
	}

	sys, err := config.LoadSystem(o.Root)
	if err != nil {
		fail("loading /etc/cloud/cloud.cfg: %v", err)
		sys = config.Config{}
	}
	ud, err := config.ParseUserData(seed.UserData)
	if err != nil {
		fail("%v", err)
	}
	cfg := config.Merge(sys, ud.Config)
	for _, s := range config.Secrets(cfg) {
		o.Log.AddSecret(s)
	}
	if stage == modules.Local {
		if ud.Kind == config.KindUnsupported {
			o.Log.Warnf("user-data ignored: %s is not supported", ud.Reason)
		}
		if len(seed.VendorData) > 0 {
			o.Log.Warnf("vendor-data ignored: not supported yet")
		}
		for _, k := range modules.UnknownKeys(ud.Config) {
			o.Log.Warnf("unsupported cloud-config key %q ignored", k)
		}
	}

	mc := modules.NewContext(&modules.Context{
		Ctx: ctx, Root: o.Root, Run: o.Runner, Log: o.Log, Cfg: cfg, UserData: ud,
		Seed: seed, State: st, IID: seed.InstanceID, NewInstance: newInstance,
		Version: o.Version, Chown: o.Chown,
	})
	for _, m := range modules.All {
		if m.Stage != stage || !st.ShouldRun(seed.InstanceID, m.Name, m.Freq) {
			continue
		}
		o.Log.Infof("running module %s", m.Name)
		if err := m.Run(mc); err != nil {
			fail("module %s: %v", m.Name, err)
		}
		if err := st.MarkDone(seed.InstanceID, m.Name, m.Freq); err != nil {
			fail("module %s: recording completion: %v", m.Name, err)
		}
	}
	if stage == modules.Final {
		finalSummary(o, seed, mc.Notices)
	}
	return errs, seed, true
}

// saveSeed copies the seed into the instance directory (user-data 0600).
func saveSeed(root *sysroot.Root, s *datasource.Seed) error {
	dir := state.InstanceDir(s.InstanceID)
	files := []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{"meta-data", s.MetaDataRaw, 0o644},
		{"user-data.txt", s.UserData, 0o600},
		{"network-config", s.NetworkConfig, 0o644},
		{"vendor-data.txt", s.VendorData, 0o600},
	}
	for _, f := range files {
		p := path.Join(dir, f.name)
		if f.data == nil {
			root.Remove(p)
			continue
		}
		if err := root.WriteFile(p, f.data, f.mode); err != nil {
			return err
		}
	}
	if err := root.WriteFile(path.Join(dir, "datasource"), []byte("DataSourceNoCloud: DataSourceNoCloud "+s.Source+"\n"), 0o644); err != nil {
		return err
	}
	return writeInstanceData(root, s)
}

// loadSeed reads the seed saved by the local stage.
func loadSeed(root *sysroot.Root, iid string) (*datasource.Seed, error) {
	if iid == "" {
		return nil, fmt.Errorf("no current instance")
	}
	dir := state.InstanceDir(iid)
	meta, err := root.ReadFile(path.Join(dir, "meta-data"))
	if err != nil {
		return nil, err
	}
	md, err := config.Parse(meta)
	if err != nil {
		return nil, err
	}
	s := &datasource.Seed{InstanceID: iid, MetaData: md, MetaDataRaw: meta}
	s.LocalHostname, _ = md.String("local-hostname")
	if src := root.ReadString(path.Join(dir, "datasource")); src != "" {
		s.Source = strings.TrimPrefix(src, "DataSourceNoCloud: DataSourceNoCloud ")
	}
	s.UserData, _ = root.ReadFile(path.Join(dir, "user-data.txt"))
	if b, err := root.ReadFile(path.Join(dir, "network-config")); err == nil {
		s.NetworkConfig = b
	}
	if b, err := root.ReadFile(path.Join(dir, "vendor-data.txt")); err == nil {
		s.VendorData = b
	}
	return s, nil
}

// writeInstanceData writes the non-sensitive /run/cloud-init/instance-data.json.
func writeInstanceData(root *sysroot.Root, s *datasource.Seed) error {
	doc := map[string]any{
		"v1": map[string]any{
			"cloud_name":     "nocloud",
			"platform":       "nocloud",
			"datasource":     "DataSourceNoCloud " + s.Source,
			"instance_id":    s.InstanceID,
			"local_hostname": s.LocalHostname,
		},
		"ds": map[string]any{"meta_data": s.MetaData},
	}
	b, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return err
	}
	return root.WriteFile(state.RunDir+"/instance-data.json", append(b, '\n'), 0o644)
}

func writeResult(st state.State, status state.Status) {
	var errs []string
	rec := map[string][]string{}
	for _, k := range state.AllStages {
		r := status.V1.Stages[k]
		if r == nil {
			continue
		}
		errs = append(errs, r.Errors...)
		for lvl, msgs := range r.RecoverableErrors {
			rec[lvl] = append(rec[lvl], msgs...)
		}
	}
	ds := ""
	if status.V1.Datasource != nil {
		ds = *status.V1.Datasource
	}
	st.WriteResult(ds, errs, rec)
}

func finalSummary(o Options, seed *datasource.Seed, notices []string) {
	up := ""
	if f := strings.Fields(o.Root.ReadString("/proc/uptime")); len(f) > 0 {
		if secs, err := strconv.ParseFloat(f[0], 64); err == nil {
			up = fmt.Sprintf(" Up %.2f seconds.", secs)
		}
	}
	for _, n := range notices {
		o.Log.Consolef("%s", n)
	}
	st := state.State{Root: o.Root}
	status := st.ReadStatus()
	nwarn := 0
	for _, k := range state.AllStages {
		if r := status.V1.Stages[k]; r != nil {
			nwarn += len(r.RecoverableErrors["WARNING"])
		}
	}
	nwarn += len(o.Log.Warnings)
	if nwarn > 0 {
		o.Log.Consolef("%d warning(s); see 'cloud-init status --long'", nwarn)
	}
	o.Log.Consolef("Cloud-init v. %s finished at %s. Datasource DataSourceNoCloud %s.%s",
		o.Version, time.Now().UTC().Format(time.RFC1123Z), seed.Source, up)
}
