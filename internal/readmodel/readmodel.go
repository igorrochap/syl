// Package readmodel builds the disk-backed values displayed by syl ui.
package readmodel

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
)

// Health describes whether a registered Project can be used right now.
type Health string

const (
	// HealthOK means the Project directory and configuration are usable.
	HealthOK Health = "ok"
	// HealthMissing means the Project directory no longer exists.
	HealthMissing Health = "missing"
	// HealthUninitialized means the Project has no syl configuration.
	HealthUninitialized Health = "uninitialized"
	// HealthInvalid means the Project configuration cannot be loaded.
	HealthInvalid Health = "invalid"
)

var (
	// ErrRunMarkerNotFound means no live-run marker points at the requested Run.
	ErrRunMarkerNotFound = errors.New("live-run marker not found")
	// ErrRunNotInterrupted means the requested Run is not safe to dismiss.
	ErrRunNotInterrupted = errors.New("run is not interrupted")
)

// Overview is the complete read model for the Overview page.
type Overview struct {
	AwaitingAnswer []Run
	LiveRuns       []Run
	Projects       []Project
}

// Project is a registered Project and its derived health.
type Project struct {
	Name             string
	Path             string
	Health           Health
	IssueTracker     config.Tracker
	ReviewLog        config.Tracker
	FirstSeen        time.Time
	LiveRunCount     int
	InterruptedCount int
}

// Run is a Run found through a Live-run marker.
type Run struct {
	ProjectName   string
	ProjectPath   string
	RunDir        string
	TicketRef     string
	Kind          runrecord.Kind
	Status        runrecord.ObservedStatus
	Activity      string
	Question      string
	Iteration     int
	MaxIterations int
	Harness       string
	Model         string
	WorkRoot      string
	Hostname      string
	PID           int
	StartedAt     time.Time
}

// ReadOverview reads the registry, live markers, Run state, and Recovery metadata links.
// It does not write state or read historical Run artifacts.
func ReadOverview(sylHome sylhome.Dir) (Overview, error) {
	return NewReader(sylHome).ReadOverview()
}

// Dismiss removes an orphaned live-run marker without touching the Run.
func Dismiss(sylHome sylhome.Dir, runDir string) error {
	return dismiss(runDir, NewReader(sylHome))
}

// DismissWithProcessLiveness dismisses a marker using the supplied process check.
func DismissWithProcessLiveness(
	sylHome sylhome.Dir,
	runDir string,
	processAlive func(int) bool,
) error {
	return dismiss(runDir, NewReaderWithProcessLiveness(sylHome, processAlive, nil))
}

func dismiss(runDir string, reader *Reader) error {
	if strings.TrimSpace(runDir) == "" {
		return errors.New("run directory is required")
	}
	resolvedRunDir, err := filepath.EvalSymlinks(runDir)
	if err != nil {
		return fmt.Errorf("resolve Run directory: %w", err)
	}

	runs, err := reader.sylHome.LiveRuns()
	if err != nil {
		return fmt.Errorf("read live-run markers: %w", err)
	}
	for _, run := range runs {
		if filepath.Clean(run.RunDir) != filepath.Clean(resolvedRunDir) {
			continue
		}
		return dismissMarker(run, reader)
	}
	return fmt.Errorf("%w: %s", ErrRunMarkerNotFound, runDir)
}

func dismissMarker(run sylhome.LiveRun, reader *Reader) error {
	_, err := reader.runs.ReadState(run.RunDir)
	if err != nil {
		return fmt.Errorf("read Run state: %w", err)
	}
	runsPath := filepath.Dir(run.RunDir)
	recoveries, err := reader.readRecoveryLinks(runsPath)
	if err != nil {
		return err
	}
	links := recoveries[filepath.Base(run.RunDir)]
	status := observeRunStatus(reader.runs, run.RunDir, run.Host, currentHostname(), links)
	if status != runrecord.ObservedInterrupted {
		return fmt.Errorf("%w: %s", ErrRunNotInterrupted, run.RunDir)
	}
	if err := run.Unmark(); err != nil {
		return fmt.Errorf("remove live-run marker: %w", err)
	}
	return nil
}

// ReadOverview reads the registry, live markers, Run state, and Recovery metadata links.
// It does not write state or read historical Run artifacts.
func (reader *Reader) ReadOverview() (Overview, error) {
	entries, err := reader.sylHome.Projects()
	if err != nil {
		return Overview{}, fmt.Errorf("read registered Projects: %w", err)
	}

	projects, projectConfigs := inspectProjects(entries, reader.warningSink)
	runs, err := reader.sylHome.LiveRuns()
	if err != nil {
		return Overview{Projects: projects}, fmt.Errorf("read live-run markers: %w", err)
	}

	localHost := currentHostname()
	recoveryIndices := make(map[string]map[string]runRecoveryLinks)
	overview := Overview{Projects: projects}
	for _, liveRun := range runs {
		runsPath := filepath.Dir(liveRun.RunDir)
		recoveries, exists := recoveryIndices[runsPath]
		if !exists {
			recoveries, err = reader.readRecoveryLinks(runsPath)
			if err != nil {
				return Overview{Projects: projects}, err
			}
			recoveryIndices[runsPath] = recoveries
		}
		observation := runObservation{
			records: reader.runs, localHost: localHost,
			links: recoveries[filepath.Base(liveRun.RunDir)],
		}
		run := buildRun(liveRun, projectConfigs, observation)
		isAwaitingAnswer := run.Status == runrecord.ObservedRunning && run.Activity == string(runrecord.AwaitingAnswer)
		if isAwaitingAnswer {
			overview.AwaitingAnswer = append(overview.AwaitingAnswer, run)
			continue
		}
		overview.LiveRuns = append(overview.LiveRuns, run)
	}

	sortRuns(overview.AwaitingAnswer)
	sortRuns(overview.LiveRuns)
	addRunCounts(&overview)
	return overview, nil
}

type projectRecord struct {
	project       Project
	configuration config.Config
	configLoaded  bool
}

func inspectProjects(entries []sylhome.RegisteredProject, sink config.ModelWarningSink) ([]Project, map[string]projectRecord) {
	projects := make([]Project, 0, len(entries))
	records := make(map[string]projectRecord, len(entries))
	for _, entry := range entries {
		path := filepath.Clean(entry.Path)
		project, configuration, loaded := inspectProject(path, entry, sink)
		projects = append(projects, project)
		records[path] = projectRecord{
			project:       project,
			configuration: configuration,
			configLoaded:  loaded,
		}
	}
	sort.Slice(projects, func(left, right int) bool { return projects[left].Path < projects[right].Path })
	return projects, records
}

func inspectProject(path string, entry sylhome.RegisteredProject, sink config.ModelWarningSink) (Project, config.Config, bool) {
	project := Project{Name: filepath.Base(path), Path: path, Health: HealthInvalid, FirstSeen: entry.FirstSeen}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		project.Health = HealthMissing
		return project, config.Config{}, false
	}
	if err != nil || !info.IsDir() {
		return project, config.Config{}, false
	}

	if _, err := os.Stat(config.Path(path)); errors.Is(err, os.ErrNotExist) {
		project.Health = HealthUninitialized
		return project, config.Config{}, false
	}
	configuration, warnings, err := config.LoadWithWarnings(path)
	if err != nil {
		return project, config.Config{}, false
	}
	config.ReportModelWarnings(sink, config.Path(path), warnings)
	project.Health = HealthOK
	project.IssueTracker = configuration.Tracker.Issues
	project.ReviewLog = configuration.Tracker.Reviews
	return project, configuration, true
}

type runObservation struct {
	records   *runrecord.Reader
	localHost string
	links     runRecoveryLinks
}

func buildRun(pointer sylhome.LiveRun, projects map[string]projectRecord, observation runObservation) Run {
	projectPath := filepath.Clean(pointer.ProjectPath)
	record := projects[projectPath]
	run := Run{
		ProjectName: filepath.Base(projectPath),
		ProjectPath: projectPath,
		RunDir:      pointer.RunDir,
		TicketRef:   pointer.TicketRef,
		PID:         pointer.PID,
		Hostname:    pointer.Host,
	}
	if record.project.Name != "" {
		run.ProjectName = record.project.Name
	}

	metadata, _ := observation.records.ReadMetadata(pointer.RunDir)
	run.Status = observeRunStatus(observation.records, pointer.RunDir, pointer.Host, observation.localHost, observation.links)
	state, err := observation.records.ReadState(pointer.RunDir)
	if err != nil {
		run.Harness = metadata.ImplementerHarness
		run.WorkRoot = metadata.WorkRoot
		return run
	}

	run.Kind = state.Kind
	run.Activity = string(state.Activity)
	run.Question = state.Question
	run.Iteration = state.Iteration
	run.MaxIterations = state.MaxIterations
	run.PID = state.PID
	run.StartedAt = state.StartedAt
	if pointer.Host == "" && state.Hostname != "" {
		run.Hostname = state.Hostname
	}
	run.WorkRoot = metadata.WorkRoot
	run.Harness, run.Model = roleConfiguration(state, metadata, record)
	return run
}

func roleConfiguration(state runrecord.State, metadata runrecord.Metadata, project projectRecord) (string, string) {
	harness := metadata.HarnessFor(state.Kind)
	model := ""
	if !project.configLoaded {
		return harness, model
	}

	role := project.configuration.Roles.Review
	if state.Kind == runrecord.Implement && state.Activity != runrecord.Reviewing {
		role = project.configuration.Roles.Implement
	}
	if harness == "" {
		harness = string(role.Harness)
	}
	return harness, role.Model
}

func currentHostname() string {
	host, err := os.Hostname()
	if err != nil {
		return ""
	}
	return host
}

func sortRuns(runs []Run) {
	sort.Slice(runs, func(left, right int) bool {
		if runs[left].StartedAt.Equal(runs[right].StartedAt) {
			return runs[left].RunDir < runs[right].RunDir
		}
		return runs[left].StartedAt.After(runs[right].StartedAt)
	})
}

func addRunCounts(overview *Overview) {
	counts := make(map[string]*Project, len(overview.Projects))
	for index := range overview.Projects {
		counts[overview.Projects[index].Path] = &overview.Projects[index]
	}
	for _, run := range append(append([]Run{}, overview.AwaitingAnswer...), overview.LiveRuns...) {
		project := counts[run.ProjectPath]
		if project == nil {
			continue
		}
		if run.Status == runrecord.ObservedInterrupted {
			project.InterruptedCount++
			continue
		}
		project.LiveRunCount++
	}
}
