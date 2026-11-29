// Package state manages /var/lib/cloud (per-instance data and semaphores)
// and the status files in /run/cloud-init, using upstream cloud-init's layout.
package state

import (
	"encoding/json"
	"path"
	"strings"
	"time"

	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

const (
	CloudDir     = "/var/lib/cloud"
	DataDir      = CloudDir + "/data"
	InstanceLink = CloudDir + "/instance"
	InstancesDir = CloudDir + "/instances"
	OnceSemDir   = CloudDir + "/sem"
	RunDir       = "/run/cloud-init"
	EnabledFile  = RunDir + "/enabled"
	DisabledFile = "/etc/cloud/cloud-init.disabled"
)

// Frequency says how often a module runs.
type Frequency string

const (
	PerInstance Frequency = "once-per-instance"
	PerAlways   Frequency = "always"
	PerOnce     Frequency = "once"
)

// State gives access to the state directories inside a root.
type State struct {
	Root *sysroot.Root
}

// InstanceDir returns the directory of an instance.
func InstanceDir(iid string) string {
	return path.Join(InstancesDir, safe(iid))
}

func safe(iid string) string {
	return strings.NewReplacer("/", "_", "..", "_").Replace(iid)
}

// CurrentInstanceID returns the recorded instance-id ("" if none).
func (s State) CurrentInstanceID() string {
	return s.Root.ReadString(DataDir + "/instance-id")
}

// PreviousInstanceID returns the instance-id before the current one.
func (s State) PreviousInstanceID() string {
	return s.Root.ReadString(DataDir + "/previous-instance-id")
}

// Begin records iid as the current instance and reports whether it is new
// (differs from the recorded one, or none was recorded).
func (s State) Begin(iid string) (bool, error) {
	cur := s.CurrentInstanceID()
	isNew := cur != iid
	for _, d := range []string{DataDir, InstanceDir(iid) + "/sem", InstanceDir(iid) + "/scripts", OnceSemDir} {
		if err := s.Root.MkdirAll(d, 0o755); err != nil {
			return false, err
		}
	}
	if isNew {
		prev := cur
		if prev == "" {
			prev = iid
		}
		if err := s.Root.WriteFile(DataDir+"/previous-instance-id", []byte(prev+"\n"), 0o644); err != nil {
			return false, err
		}
		if err := s.Root.WriteFile(DataDir+"/instance-id", []byte(iid+"\n"), 0o644); err != nil {
			return false, err
		}
	}
	if err := s.Root.Symlink(InstanceDir(iid), InstanceLink); err != nil {
		return false, err
	}
	return isNew, nil
}

func (s State) semPath(iid, name string, freq Frequency) string {
	if freq == PerOnce {
		return path.Join(OnceSemDir, "config_"+name+".once")
	}
	return path.Join(InstanceDir(iid), "sem", "config_"+name)
}

// ShouldRun reports whether a module with this frequency still has to run.
func (s State) ShouldRun(iid, name string, freq Frequency) bool {
	if freq == PerAlways {
		return true
	}
	return !s.Root.Exists(s.semPath(iid, name, freq))
}

// MarkDone records that a module ran.
func (s State) MarkDone(iid, name string, freq Frequency) error {
	if freq == PerAlways {
		return nil
	}
	return s.Root.WriteFile(s.semPath(iid, name, freq), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
}

// StageResult is one stage's entry in status.json.
type StageResult struct {
	Start             *float64            `json:"start"`
	Finished          *float64            `json:"finished"`
	Errors            []string            `json:"errors"`
	RecoverableErrors map[string][]string `json:"recoverable_errors"`
}

// Status mirrors the parts of upstream's status.json that tools read.
type Status struct {
	V1 StatusV1 `json:"v1"`
}

// StatusV1 is the "v1" object of status.json.
type StatusV1 struct {
	Datasource *string                 `json:"datasource"`
	Stage      *string                 `json:"stage"`
	Disabled   bool                    `json:"lunar_disabled,omitempty"`
	Stages     map[string]*StageResult `json:"stages"`
}

// Stage keys used in status.json.
const (
	StageLocal   = "init-local"
	StageNetwork = "init"
	StageFinal   = "modules-final"
)

// AllStages lists stages in boot order.
var AllStages = []string{StageLocal, StageNetwork, StageFinal}

// FreshStatus returns an empty status with all stages present.
func FreshStatus() Status {
	return fill(Status{})
}

func fill(st Status) Status {
	if st.V1.Stages == nil {
		st.V1.Stages = map[string]*StageResult{}
	}
	for _, k := range AllStages {
		if st.V1.Stages[k] == nil {
			st.V1.Stages[k] = &StageResult{}
		}
		r := st.V1.Stages[k]
		if r.Errors == nil {
			r.Errors = []string{}
		}
		if r.RecoverableErrors == nil {
			r.RecoverableErrors = map[string][]string{}
		}
	}
	return st
}

// ReadStatus reads /run/cloud-init/status.json (fresh status if missing).
func (s State) ReadStatus() Status {
	st := Status{}
	if b, err := s.Root.ReadFile(RunDir + "/status.json"); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return fill(st)
}

// WriteStatus writes status.json to /run/cloud-init and /var/lib/cloud/data.
func (s State) WriteStatus(st Status) error {
	b, err := json.MarshalIndent(st, "", " ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := s.Root.WriteFile(RunDir+"/status.json", b, 0o644); err != nil {
		return err
	}
	if s.Root.IsDir(CloudDir) {
		_ = s.Root.WriteFile(DataDir+"/status.json", b, 0o644)
	}
	return nil
}

// WriteResult writes result.json once the final stage is done.
func (s State) WriteResult(datasource string, errs []string, recoverable map[string][]string) error {
	if errs == nil {
		errs = []string{}
	}
	if recoverable == nil {
		recoverable = map[string][]string{}
	}
	b, err := json.MarshalIndent(map[string]any{"v1": map[string]any{
		"datasource": datasource, "errors": errs, "recoverable_errors": recoverable,
	}}, "", " ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := s.Root.WriteFile(RunDir+"/result.json", b, 0o644); err != nil {
		return err
	}
	if s.Root.IsDir(CloudDir) {
		_ = s.Root.WriteFile(DataDir+"/result.json", b, 0o644)
	}
	return nil
}

// Now returns the current time as epoch seconds, for status timestamps.
func Now() *float64 {
	f := float64(time.Now().UnixNano()) / 1e9
	return &f
}
