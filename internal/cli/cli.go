// Package cli contains the in-process command entrypoint used by syl and its tests.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"

	"github.com/igorrochap/syl/internal/adapters/git"
	"github.com/igorrochap/syl/internal/adapters/notify"
	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/initializer"
	"github.com/igorrochap/syl/internal/orchestration"
	"github.com/igorrochap/syl/internal/readmodel"
	"github.com/igorrochap/syl/internal/sylhome"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/updater"
	"github.com/igorrochap/syl/internal/version"
	"github.com/igorrochap/syl/internal/web"
	"github.com/spf13/cobra"
)

type Dependencies struct {
	ClaudeConfigDir string
	Input           io.Reader
	InitProbe       func(string) initializer.ProbeResults
	Harnesses       func(root string) map[string]harness.Adapter
	Notifier        orchestration.Notifier
	GH              func(root string) tracker.GHRunner
	GLab            func(root string) tracker.GLabRunner
	Git             func(root string) orchestration.GitRunner
	Commitgen       orchestration.CommitgenRunner
	GateRunner      orchestration.GateRunner
	Updater         updater.Runner
	BrowserOpener   func(url string) error
	Listen          func(network, address string) (net.Listener, error)
	Clock           ui.Clock
}

type App struct {
	originRoot      string
	workRoot        string
	sylHome         sylhome.Dir
	deps            Dependencies
	harnessAdapters map[string]harness.Adapter
}

type warningReporterContextKey struct{}

type modelWarningReporter struct {
	mu     sync.Mutex
	writer io.Writer
	seen   map[string]bool
}

func newModelWarningReporter(writer io.Writer) *modelWarningReporter {
	return &modelWarningReporter{writer: writer, seen: make(map[string]bool)}
}

func (reporter *modelWarningReporter) report(path string, warning config.ModelWarning) {
	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	key := filepath.Clean(path) + ":" + warning.Field
	if reporter.seen[key] {
		return
	}
	reporter.seen[key] = true
	_, _ = fmt.Fprintf(reporter.writer, "syl: warning: %s\n", warning.Error())
}

func warningReporter(ctx context.Context) *modelWarningReporter {
	reporter, _ := ctx.Value(warningReporterContextKey{}).(*modelWarningReporter)
	return reporter
}

func warningSink(ctx context.Context) config.ModelWarningSink {
	reporter := warningReporter(ctx)
	if reporter == nil {
		return nil
	}
	return reporter.report
}

type implementCommandOptions struct {
	additionalContext string
	reviewContext     string
	verbose           bool
	raw               bool
	useWorktree       bool
	base              string
	publishOnApprove  bool
	recovery          *orchestration.RecoveryOptions
}

// New constructs an in-process CLI application with its three filesystem roots.
func New(originRoot, workRoot string, sylHome sylhome.Dir, deps Dependencies) *App {
	if originRoot == "" {
		originRoot = "."
	}
	if workRoot == "" {
		workRoot = originRoot
	}
	if deps.Updater == nil {
		deps.Updater = updater.Default()
	}
	return &App{originRoot: originRoot, workRoot: workRoot, sylHome: sylHome, deps: deps}
}

func (a *App) Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	reporter := newModelWarningReporter(stderr)
	ctx = context.WithValue(ctx, warningReporterContextKey{}, reporter)

	command := a.Command()
	command.SetContext(ctx)
	command.SetArgs(args)
	command.SetOut(stdout)
	command.SetErr(stderr)
	if a.deps.Input != nil {
		command.SetIn(a.deps.Input)
	}
	if err := command.ExecuteContext(ctx); err != nil {
		if errors.Is(err, initializer.ErrSyncDrift) {
			return 1
		}
		message := "syl: " + err.Error()
		if renderErr := ui.New(stderr, ui.DetectCaps(stderr)).Text(message); renderErr != nil {
			_, _ = fmt.Fprintln(stderr, message)
		}
		return 1
	}
	return 0
}

func (a *App) Command() *cobra.Command {
	root := &cobra.Command{
		Use:           "syl",
		Short:         "orchestrate an agentic coding workflow",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	root.AddCommand(
		a.initCommand(),
		a.syncCommand(),
		a.planCommand(),
		a.implementCommand(),
		a.recoverCommand(),
		a.reviewCommand(),
		a.resumeCommand(),
		a.usageCommand(),
		a.uiCommand(),
		a.versionCommand(),
		a.updateCommand(),
	)
	return root
}

func (a *App) uiCommand() *cobra.Command {
	var port int
	var noOpen bool
	command := &cobra.Command{
		Use:   "ui",
		Short: "serve the local Overview web panel",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runUICommand(cmd, port, noOpen)
		},
	}
	command.Flags().IntVar(&port, "port", 7777, "listen on this loopback port")
	command.Flags().BoolVar(&noOpen, "no-open", false, "do not open the Overview in a browser")
	return command
}

func (a *App) runUICommand(cmd *cobra.Command, port int, noOpen bool) error {
	listener, server, err := a.newUIServer(port, warningSink(cmd.Context()))
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()

	renderer := ui.New(cmd.OutOrStdout(), ui.DetectCaps(cmd.OutOrStdout()))
	startupRows, err := a.renderUIStartup(cmd.Context(), renderer, port, noOpen)
	if err != nil {
		return fmt.Errorf("write ui banner: %w", err)
	}
	if err := a.renderUIBrowserStatus(renderer, port, noOpen, startupRows); err != nil {
		return fmt.Errorf("write ui browser status: %w", err)
	}
	if err := renderer.Text("Press Ctrl-C to stop."); err != nil {
		return fmt.Errorf("write ui stop instruction: %w", err)
	}
	return a.serveUI(cmd.Context(), server, listener, renderer)
}

func (a *App) newUIServer(port int, sink config.ModelWarningSink) (net.Listener, *web.Server, error) {
	if port < 1 || port > 65535 {
		return nil, nil, fmt.Errorf("ui port must be between 1 and 65535, got %d", port)
	}
	listener, err := a.uiListener(port)
	if err != nil {
		return nil, nil, fmt.Errorf("start ui on port %d: %w", port, err)
	}
	server, err := web.New(a.sylHome, port, sink)
	if err != nil {
		_ = listener.Close()
		return nil, nil, err
	}
	return listener, server, nil
}

func (a *App) renderUIStartup(ctx context.Context, renderer *ui.Renderer, port int, noOpen bool) ([]ui.Field, error) {
	overview, projectsAvailable, liveRunsAvailable := readUIOverview(a.sylHome, warningSink(ctx))
	return renderUIStartupBanner(renderer, port, a.sylHome.String(), overview, projectsAvailable, liveRunsAvailable, noOpen)
}

func readUIOverview(sylHome sylhome.Dir, sink config.ModelWarningSink) (readmodel.Overview, bool, bool) {
	overview, err := readmodel.NewReaderWithModelWarningSink(sylHome, sink).ReadOverview()
	if err == nil {
		return overview, true, true
	}
	if overview.Projects != nil {
		return overview, true, false
	}
	return overview, false, false
}

func (a *App) renderUIBrowserStatus(renderer *ui.Renderer, port int, noOpen bool, startupRows []ui.Field) error {
	if noOpen {
		return nil
	}
	status := "opened"
	if err := a.openBrowser(fmt.Sprintf("http://127.0.0.1:%d/", port)); err != nil {
		status = fmt.Sprintf("could not open (%s); open the URL above", err)
	}
	browserRow := ui.Field{Label: "browser", Value: status}
	rows := append(append([]ui.Field{}, startupRows...), browserRow)
	return renderer.BannerRow(browserRow, rows)
}

func (a *App) serveUI(ctx context.Context, server *web.Server, listener net.Listener, renderer *ui.Renderer) error {
	contextToCancel, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	if err := server.Serve(contextToCancel, listener); err != nil {
		return err
	}
	return renderer.Text("syl ui stopped.")
}

func renderUIStartupBanner(renderer *ui.Renderer, port int, sylHome string, overview readmodel.Overview, projectsAvailable, liveRunsAvailable, noOpen bool) ([]ui.Field, error) {
	projects := "unavailable"
	liveRuns := "unavailable"
	if projectsAvailable {
		projects = fmt.Sprintf("%d", len(overview.Projects))
	}
	if liveRunsAvailable {
		liveRunCount := len(overview.LiveRuns) + len(overview.AwaitingAnswer)
		liveRuns = fmt.Sprintf("%d", liveRunCount)
		if len(overview.AwaitingAnswer) > 0 {
			liveRuns += fmt.Sprintf(" (%d awaiting answer)", len(overview.AwaitingAnswer))
		}
	}
	rows := []ui.Field{
		{Label: "syl home", Value: sylHome},
		{Label: "projects", Value: projects},
		{Label: "live runs", Value: liveRuns},
	}
	if noOpen {
		rows = append(rows, ui.Field{Label: "browser", Value: "not opened (--no-open)"})
	}
	err := renderer.Banner(ui.Banner{
		Title: fmt.Sprintf("syl ui — http://127.0.0.1:%d/", port),
		Rows:  rows,
	})
	return rows, err
}

func (a *App) uiListener(port int) (net.Listener, error) {
	if a.deps.Listen != nil {
		return a.deps.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	}
	return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
}

func (a *App) openBrowser(url string) error {
	if a.deps.BrowserOpener != nil {
		return a.deps.BrowserOpener(url)
	}
	return openBrowser(url)
}

func (a *App) syncCommand() *cobra.Command {
	var dryRun bool
	var check bool
	var all bool
	var overwriteLocal bool
	var showDiff bool
	var only []string
	command := &cobra.Command{
		Use:   "sync [--diff] [skill ...]",
		Short: "synchronize installed skills",
		Args: func(cmd *cobra.Command, args []string) error {
			if showDiff {
				return nil
			}
			return cobra.NoArgs(cmd, args)
		},
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if overwriteLocal && !all {
				return errors.New("--overwrite-local requires --all")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if showDiff {
				return initializer.SyncDiff(a.originRoot, args, cmd.OutOrStdout())
			}
			return initializer.Sync(a.originRoot, initializer.SyncOptions{
				Input: cmd.InOrStdin(), Output: cmd.OutOrStdout(), DryRun: dryRun, Check: check, All: all, OverwriteLocal: overwriteLocal,
				Interactive: isTerminal(cmd.InOrStdin()), Only: only,
			})
		},
	}
	command.Flags().BoolVar(&dryRun, "dry-run", false, "show the skill drift report without changing files")
	command.Flags().BoolVar(&check, "check", false, "exit non-zero when installed skills have drift")
	command.Flags().BoolVar(&all, "all", false, "update every safe differing skill without prompting")
	command.Flags().BoolVar(&overwriteLocal, "overwrite-local", false, "replace locally modified skills; requires --all")
	command.Flags().BoolVar(&showDiff, "diff", false, "show unified diffs without changing files")
	command.Flags().StringSliceVar(&only, "only", nil, "limit sync to comma-separated skill names")
	command.MarkFlagsMutuallyExclusive("diff", "dry-run")
	command.MarkFlagsMutuallyExclusive("diff", "all")
	command.MarkFlagsMutuallyExclusive("diff", "only")
	command.MarkFlagsMutuallyExclusive("check", "all")
	command.MarkFlagsMutuallyExclusive("check", "diff")
	return command
}

func isTerminal(input io.Reader) bool {
	file, ok := input.(*os.File)
	return ok && ui.IsTerminal(file)
}

func (a *App) implementCommand() *cobra.Command {
	var raw bool
	var verbose bool
	var additionalContext string
	var reviewContext string
	var useWorktree bool
	var base string
	var publishOnApprove bool
	command := &cobra.Command{
		Use:   "implement N",
		Short: "implement the current issue",
		Long: "implement the current issue\n\n" +
			"A fresh --worktree checkout starts with only the tracked tree. Set " +
			"[worktree] setup = \"...\" in .syl/config.toml to provision its " +
			"dependencies before the harness starts. Set [worktree] copy = [...] " +
			"to copy ignored, non-reproducible artifacts such as .env files; copied " +
			"secrets land under the worktree root.\n\n" + orchestration.QuestionInputHelp,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runImplementCommand(cmd, args, implementCommandOptions{
				additionalContext: additionalContext,
				reviewContext:     reviewContext,
				verbose:           verbose,
				raw:               raw,
				useWorktree:       useWorktree,
				base:              base,
				publishOnApprove:  publishOnApprove,
			})
		},
	}
	command.Flags().BoolVar(&verbose, "verbose", false, "stream assistant prose and tool lines under Activity spans")
	command.Flags().BoolVar(&raw, "raw", false, "pass the harness output through untouched")
	command.Flags().StringVar(&additionalContext, "implement-context", "", "additional context for the implementer Role")
	command.Flags().StringVar(&reviewContext, "review-context", "", "additional context for the reviewer Role")
	command.Flags().BoolVar(&useWorktree, "worktree", false, "run in a dedicated worktree; fresh worktrees contain only the tracked tree, so use [worktree] setup to provision dependencies")
	command.Flags().StringVar(&base, "base", "", "branch the worktree from this ref (defaults to HEAD)")
	command.Flags().BoolVar(&publishOnApprove, "pr-on-approve", false, "commit, push, and open a draft pull request after approval")
	command.MarkFlagsMutuallyExclusive("raw", "verbose")
	return command
}

func (a *App) runImplementCommand(cmd *cobra.Command, args []string, commandOptions implementCommandOptions) error {
	projectConfig, issueTracker, ticket, err := a.preflightImplementTarget(cmd, args, commandOptions)
	if err != nil {
		return err
	}
	provisionedWorktree, statusTracker, workRoot, err := a.prepareImplementCommandWorktree(
		cmd, projectConfig, ticket, issueTracker, commandOptions,
	)
	if err != nil {
		return err
	}
	return a.runImplementLoop(cmd, projectConfig, ticket, statusTracker, provisionedWorktree, workRoot, commandOptions)
}

func (a *App) preflightImplementTarget(
	cmd *cobra.Command,
	args []string,
	commandOptions implementCommandOptions,
) (config.Config, tracker.Tracker, tracker.Ticket, error) {
	if strings.TrimSpace(commandOptions.base) != "" && !commandOptions.useWorktree {
		return config.Config{}, nil, tracker.Ticket{}, errors.New("--base requires --worktree")
	}
	projectConfig, issueTracker, ticket, err := a.resolveImplementTarget(cmd.Context(), args, cmd.ErrOrStderr(), commandOptions.publishOnApprove)
	if err != nil {
		return config.Config{}, nil, tracker.Ticket{}, err
	}
	if commandOptions.publishOnApprove {
		if _, err := a.gitRunner(a.originRoot).Run(cmd.Context(), "remote", "get-url", "origin"); err != nil {
			return config.Config{}, nil, tracker.Ticket{}, fmt.Errorf("--pr-on-approve requires an origin remote (%v): %w", err, tracker.ErrNoRemote)
		}
	}
	return projectConfig, issueTracker, ticket, nil
}

func (a *App) runImplementLoop(
	cmd *cobra.Command,
	projectConfig config.Config,
	ticket tracker.Ticket,
	statusTracker tracker.Tracker,
	provisionedWorktree *orchestration.Worktree,
	workRoot string,
	commandOptions implementCommandOptions,
) error {
	implementer, err := a.harnessAtRoot("implement", projectConfig.Roles.Implement.Harness, workRoot)
	if err != nil {
		return a.cleanupProvisionedWorktree(cmd.Context(), provisionedWorktree, err)
	}
	reviewer, err := a.harnessAtRoot("review", projectConfig.Roles.Review.Harness, workRoot)
	if err != nil {
		return a.cleanupProvisionedWorktree(cmd.Context(), provisionedWorktree, err)
	}
	transcript := ui.NewCompactTranscript()
	return orchestration.RunImplement(cmd.Context(), orchestration.ImplementOptions{
		ClaudeConfigDir: a.deps.ClaudeConfigDir,
		OriginRoot:      a.originRoot, WorkRoot: workRoot, OpenRun: orchestration.NewDiskRunOpener(a.originRoot, a.sylHome, cmd.ErrOrStderr()), ProjectConfig: projectConfig, IssueTracker: statusTracker, Ticket: ticket,
		Implementer: implementer, Reviewer: reviewer, Git: a.gitRunner(workRoot), OriginGit: a.gitRunner(a.originRoot),
		Commitgen:  a.deps.Commitgen,
		GateRunner: a.deps.GateRunner,
		Notifier:   a.notifier(projectConfig.Notifications.Enabled), Input: cmd.InOrStdin(), Output: cmd.OutOrStdout(),
		Context:             commandOptions.additionalContext,
		ReviewContext:       commandOptions.reviewContext,
		ErrorOutput:         cmd.ErrOrStderr(),
		Verbose:             commandOptions.verbose,
		Raw:                 commandOptions.raw,
		Clock:               a.deps.Clock,
		CompactTranscript:   transcript,
		PublishOnApprove:    commandOptions.publishOnApprove,
		ProvisionedWorktree: provisionedWorktree,
		Recovery:            commandOptions.recovery,
		WorktreeSetup:       projectConfig.Worktree.Setup,
		IdentificationBanner: func(artifactDir string) error {
			worktreePath := provisionedWorktreePath(provisionedWorktree)
			relativeArtifactDir, err := filepath.Rel(a.originRoot, artifactDir)
			if err != nil {
				return fmt.Errorf("make run artifacts path relative to project root: %w", err)
			}
			rows := []ui.Field{
				{
					Label: "implementer",
					Value: fmt.Sprintf("%s · %s · effort %s%s",
						projectConfig.Roles.Implement.Harness, projectConfig.Roles.Implement.Model, projectConfig.Roles.Implement.Effort, contextIndicator(commandOptions.additionalContext)),
				},
				{
					Label: "reviewer",
					Value: fmt.Sprintf("%s · %s · effort %s%s",
						projectConfig.Roles.Review.Harness, projectConfig.Roles.Review.Model, projectConfig.Roles.Review.Effort, contextIndicator(commandOptions.reviewContext)),
				},
				{Label: "max iterations", Value: fmt.Sprintf("%d", projectConfig.Loop.MaxIterations)},
				{Label: "run artifacts", Value: relativeArtifactDir},
			}
			if worktreePath != "" {
				rows = append(rows, ui.Field{Label: "worktree", Value: worktreePath})
			}
			if err := ui.NewWithCompactTranscript(cmd.OutOrStdout(), ui.DetectCaps(cmd.OutOrStdout()), transcript).Banner(ui.Banner{
				Title: fmt.Sprintf("syl implement #%d — %s", ticket.Number, ticket.Title),
				Rows:  rows,
			}); err != nil {
				return fmt.Errorf("write implement banner: %w", err)
			}
			return nil
		},
	})
}

func provisionedWorktreePath(worktree *orchestration.Worktree) string {
	if worktree == nil {
		return ""
	}
	return worktree.Path
}

func (a *App) resolveImplementTarget(ctx context.Context, args []string, stderr io.Writer, publishOnApprove bool) (config.Config, tracker.Tracker, tracker.Ticket, error) {
	projectConfig, err := a.loadProjectConfig(ctx, stderr)
	if err != nil {
		return config.Config{}, nil, tracker.Ticket{}, err
	}
	if len(args) == 0 {
		return config.Config{}, nil, tracker.Ticket{}, errors.New("implement requires an issue reference (N or #N)")
	}
	issueTracker, err := a.newIssueTracker(projectConfig)
	if err != nil {
		return config.Config{}, nil, tracker.Ticket{}, err
	}
	if publishOnApprove {
		if err := tracker.RequirePullRequestCreator(issueTracker); err != nil {
			return config.Config{}, nil, tracker.Ticket{}, err
		}
	}
	ticket, err := issueTracker.Resolve(ctx, args[0])
	if err != nil {
		return config.Config{}, nil, tracker.Ticket{}, err
	}
	return projectConfig, issueTracker, ticket, nil
}

func (a *App) prepareImplementCommandWorktree(
	cmd *cobra.Command,
	projectConfig config.Config,
	ticket tracker.Ticket,
	issueTracker tracker.Tracker,
	commandOptions implementCommandOptions,
) (*orchestration.Worktree, tracker.Tracker, string, error) {
	if !commandOptions.useWorktree {
		return nil, issueTracker, a.workRoot, nil
	}
	provisionedWorktree, statusTracker, err := a.provisionImplementWorktree(
		cmd.Context(), projectConfig, ticket, commandOptions.base, issueTracker, commandOptions.publishOnApprove,
	)
	if err != nil {
		return nil, nil, "", err
	}
	return provisionedWorktree, statusTracker, provisionedWorktree.Path, nil
}

func (a *App) provisionImplementWorktree(
	ctx context.Context,
	projectConfig config.Config,
	ticket tracker.Ticket,
	base string,
	issueTracker tracker.Tracker,
	capturePullRequestBase bool,
) (*orchestration.Worktree, tracker.Tracker, error) {
	provisioned, err := orchestration.ProvisionWorktree(ctx, orchestration.WorktreeOptions{
		OriginRoot:             a.originRoot,
		ProjectConfig:          projectConfig,
		Ticket:                 ticket,
		Base:                   base,
		CapturePullRequestBase: capturePullRequestBase,
		Git:                    a.gitRunner(a.originRoot),
		GitForWorktree:         a.gitRunner,
		OriginGit:              a.gitRunner(a.originRoot),
	})
	if err != nil {
		return nil, nil, err
	}
	statusTracker := issueTracker
	if projectConfig.Tracker.Issues == config.TrackerLocal {
		originTracker, trackerErr := tracker.NewLocal(a.originRoot, "")
		if trackerErr != nil {
			return nil, nil, a.cleanupProvisionedWorktree(ctx, &provisioned, trackerErr)
		}
		if trackerErr := originTracker.CopyTicketTo(ctx, ticket.Number, provisioned.Path); trackerErr != nil {
			return nil, nil, a.cleanupProvisionedWorktree(ctx, &provisioned, trackerErr)
		}
		statusTracker, err = tracker.NewLocal(provisioned.Path, "")
		if err != nil {
			return nil, nil, a.cleanupProvisionedWorktree(ctx, &provisioned, err)
		}
	}
	return &provisioned, statusTracker, nil
}

func (a *App) cleanupProvisionedWorktree(ctx context.Context, worktree *orchestration.Worktree, cause error) error {
	if worktree == nil {
		return cause
	}
	if err := orchestration.RemoveWorktree(ctx, a.gitRunner(a.originRoot), *worktree); err != nil {
		return errors.Join(cause, fmt.Errorf("remove worktree after setup failure: %w", err))
	}
	return cause
}

func (a *App) reviewCommand() *cobra.Command {
	var raw bool
	var verbose bool
	var additionalContext string
	command := &cobra.Command{
		Use:   "review [N]",
		Short: "review the current working-tree changes",
		Long:  "review the current working-tree changes\n\n" + orchestration.QuestionInputHelp,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			projectConfig, err := a.loadProjectConfig(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if projectConfig.Tracker.Reviews.IsRemote() && len(args) == 0 {
				return errors.New("remote review logging requires an issue reference (N or #N)")
			}

			ticket, ticketRef, reviewTracker, err := a.resolveReviewTicket(cmd.Context(), args, projectConfig)
			if err != nil {
				return err
			}
			adapter, err := a.harness("review", projectConfig.Roles.Review.Harness)
			if err != nil {
				return err
			}
			transcript := ui.NewCompactTranscript()
			return orchestration.RunReview(cmd.Context(), orchestration.ReviewOptions{
				ClaudeConfigDir: a.deps.ClaudeConfigDir,
				OriginRoot:      a.originRoot, WorkRoot: a.workRoot, OpenRun: orchestration.NewDiskRunOpener(a.originRoot, a.sylHome, cmd.ErrOrStderr()), ProjectConfig: projectConfig, ReviewTracker: reviewTracker,
				Ticket: ticket, TicketRef: ticketRef, Context: additionalContext, Adapter: adapter, Input: cmd.InOrStdin(), Output: cmd.OutOrStdout(),
				Raw: raw, Verbose: verbose, Clock: a.deps.Clock, CompactTranscript: transcript,
				Notifier: a.notifier(projectConfig.Notifications.Enabled), Git: a.gitRunner(a.workRoot),
				TranscriptUsage: projectConfig.Roles.Review.Harness == config.HarnessClaude,
				IdentificationBanner: func() error {
					heading := "syl review — working tree"
					if ticket != nil {
						heading = fmt.Sprintf("syl review %s — %s", ticketRef, ticket.Title)
					}
					if err := ui.NewWithCompactTranscript(cmd.OutOrStdout(), ui.DetectCaps(cmd.OutOrStdout()), transcript).Banner(ui.Banner{
						Title: heading,
						Rows: []ui.Field{{Label: "reviewer", Value: fmt.Sprintf("%s · %s · effort %s%s",
							projectConfig.Roles.Review.Harness, projectConfig.Roles.Review.Model, projectConfig.Roles.Review.Effort, contextIndicator(additionalContext))}},
					}); err != nil {
						return fmt.Errorf("write review banner: %w", err)
					}
					return nil
				},
			})
		},
	}
	command.Flags().BoolVar(&raw, "raw", false, "pass the harness output through untouched")
	command.Flags().BoolVar(&verbose, "verbose", false, "stream assistant prose and tool lines under Activity spans")
	command.Flags().StringVar(&additionalContext, "context", "", "additional context for the reviewer Role")
	command.MarkFlagsMutuallyExclusive("raw", "verbose")
	return command
}

func canonicalIssueReference(reference string) string {
	reference = strings.TrimSpace(reference)
	if strings.HasPrefix(reference, "#") {
		return reference
	}
	return "#" + reference
}

func (a *App) resolveReviewTicket(ctx context.Context, args []string, projectConfig config.Config) (*tracker.Ticket, string, tracker.Tracker, error) {
	if len(args) == 0 {
		return nil, "", nil, nil
	}
	issueTracker, err := a.newIssueTracker(projectConfig)
	if err != nil {
		return nil, "", nil, err
	}
	resolved, err := issueTracker.Resolve(ctx, args[0])
	if err != nil {
		return nil, "", nil, err
	}
	var reviewTracker tracker.Tracker
	if projectConfig.Tracker.Reviews.IsRemote() {
		reviewTracker = issueTracker
	}
	return &resolved, canonicalIssueReference(args[0]), reviewTracker, nil
}

func (a *App) planCommand() *cobra.Command {
	var spec bool
	var grill bool
	var withDocs bool
	var noRemote bool
	command := &cobra.Command{
		Use:   "plan [target]",
		Short: "plan work in an interactive planner session",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			projectConfig, err := a.loadProjectConfig(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			adapter, err := a.harness("plan", projectConfig.Roles.Plan.Harness)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				return errors.New("plan requires a topic")
			}
			if withDocs && !grill {
				return errors.New("--with-docs requires --grill")
			}
			issueTracker, err := a.newIssueTracker(projectConfig)
			if err != nil {
				return err
			}
			heading := "syl plan"
			if target := strings.TrimSpace(args[0]); target != "" {
				heading += " " + target
			}
			if err := ui.New(cmd.OutOrStdout(), ui.DetectCaps(cmd.OutOrStdout())).Banner(ui.Banner{
				Title: heading,
				Rows: []ui.Field{{
					Label: "planner",
					Value: fmt.Sprintf("%s · %s · effort %s",
						projectConfig.Roles.Plan.Harness, projectConfig.Roles.Plan.Model, projectConfig.Roles.Plan.Effort),
				}},
			}); err != nil {
				return fmt.Errorf("write plan banner: %w", err)
			}
			return orchestration.RunPlan(cmd.Context(), orchestration.PlanOptions{
				WorkRoot: a.workRoot, Topic: args[0], TrackerName: projectConfig.Tracker.Issues,
				Role: projectConfig.Roles.Plan, IssueTracker: issueTracker, Adapter: adapter,
				Output: cmd.OutOrStdout(), Spec: spec, Grill: grill, WithDocs: withDocs, NoRemote: noRemote,
			})
		},
	}
	command.Flags().BoolVar(&spec, "spec", false, "produce a spec before tickets")
	command.Flags().BoolVar(&grill, "grill", false, "grill the topic before producing output")
	command.Flags().BoolVar(&withDocs, "with-docs", false, "create supporting docs while grilling")
	command.Flags().BoolVar(&noRemote, "no-remote", false, "allow planning without an origin on remote trackers")
	return command
}

func (a *App) initCommand() *cobra.Command {
	var yes, dryRun bool
	var issues, reviews, skills, configPath string
	command := &cobra.Command{
		Use:   "init",
		Short: "scaffold a project for the syl workflow",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			options, err := parseInitOptions(cmd, yes, dryRun, configPath, issues, reviews, skills)
			if err != nil {
				return err
			}
			options.Probe = a.deps.InitProbe
			if err := initializer.RunWithOptions(a.originRoot, cmd.InOrStdin(), cmd.OutOrStdout(), options); err != nil {
				return err
			}
			if options.DryRun {
				return nil
			}
			if _, err := a.loadProjectConfig(cmd.Context(), cmd.ErrOrStderr()); err != nil {
				return err
			}
			return nil
		},
	}
	command.Flags().BoolVar(&yes, "yes", false, "accept defaults and apply changes without prompts")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "show planned changes without writing files")
	command.Flags().StringVar(&configPath, "config", "", "seed init answers from a config.toml file")
	command.Flags().StringVar(&issues, "issues", "", "issues tracker for non-interactive init (github, local, gitlab)")
	command.Flags().StringVar(&reviews, "reviews", "", "review log for non-interactive init (github, local, gitlab)")
	command.Flags().StringVar(&skills, "skills", "", "comma-separated optional skills for non-interactive init")
	return command
}

func parseInitOptions(cmd *cobra.Command, yes, dryRun bool, configPath, issues, reviews, skills string) (initializer.Options, error) {
	for _, name := range []string{"issues", "reviews", "skills"} {
		if cmd.Flags().Changed(name) && !yes {
			return initializer.Options{}, fmt.Errorf("--%s requires --yes", name)
		}
	}
	options := initializer.Options{Yes: yes, DryRun: dryRun}
	parsedConfigPath, err := parseInitConfigPath(cmd, configPath)
	if err != nil {
		return initializer.Options{}, err
	}
	options.ConfigPath = parsedConfigPath
	if cmd.Flags().Changed("issues") {
		options.Issues = &issues
	}
	if cmd.Flags().Changed("reviews") {
		options.Reviews = &reviews
	}
	if cmd.Flags().Changed("skills") && skills != "" {
		options.Skills = strings.Split(skills, ",")
		for index := range options.Skills {
			options.Skills[index] = strings.TrimSpace(options.Skills[index])
		}
	}
	return options, nil
}

func parseInitConfigPath(cmd *cobra.Command, configPath string) (string, error) {
	if !cmd.Flags().Changed("config") {
		return "", nil
	}
	if configPath == "" {
		return "", fmt.Errorf("--config requires a file path")
	}
	return configPath, nil
}

func (a *App) versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "print the running binary's version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version.String())
			return err
		},
	}
}

func (a *App) updateCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "update",
		Short: "update syl to the latest release",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			result, err := a.deps.Updater.Update(cmd.Context(), version.Version)
			if err != nil {
				return fmt.Errorf("update syl: %w", err)
			}
			if result.Updated {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "updated %s -> %s\n", result.CurrentVersion, result.LatestVersion)
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "syl is already up to date (%s)\n", result.LatestVersion)
			return err
		},
	}
}

func (a *App) stubCommand(name, description string) *cobra.Command {
	return &cobra.Command{
		Use:   name,
		Short: description,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := a.loadProjectConfig(cmd.Context(), cmd.ErrOrStderr()); err != nil {
				return err
			}
			return fmt.Errorf("%s: not implemented yet", name)
		},
	}
}

func (a *App) loadProjectConfig(ctx context.Context, stderr io.Writer) (config.Config, error) {
	projectConfig, warnings, err := config.LoadWithWarnings(a.originRoot)
	if err != nil {
		return config.Config{}, err
	}
	config.ReportModelWarnings(warningSink(ctx), config.Path(a.originRoot), warnings)
	a.registerProject(stderr)
	return projectConfig, nil
}

func (a *App) registerProject(stderr io.Writer) {
	if err := a.sylHome.RegisterProject(a.originRoot); err != nil {
		_, _ = fmt.Fprintf(stderr, "syl: warning: project registry: %v\n", err)
	}
}

func (a *App) harness(role string, name config.Harness) (harness.Adapter, error) {
	if a.harnessAdapters == nil && a.deps.Harnesses != nil {
		a.harnessAdapters = a.deps.Harnesses(a.workRoot)
	}
	adapter, ok := a.harnessAdapters[string(name)]
	if !ok || adapter == nil {
		return nil, fmt.Errorf("%s harness %q is not configured", role, name)
	}
	return adapter, nil
}

func (a *App) harnessAtRoot(role string, name config.Harness, root string) (harness.Adapter, error) {
	if root == a.workRoot {
		return a.harness(role, name)
	}
	if a.deps.Harnesses == nil {
		return nil, fmt.Errorf("%s harness %q is not configured", role, name)
	}
	adapter, ok := a.deps.Harnesses(root)[string(name)]
	if !ok || adapter == nil {
		return nil, fmt.Errorf("%s harness %q is not configured", role, name)
	}
	return adapter, nil
}

func (a *App) gitRunner(root string) orchestration.GitRunner {
	if a.deps.Git != nil {
		return a.deps.Git(root)
	}
	return git.ExecGitRunner{Dir: root}
}

func (a *App) notifier(enabled bool) orchestration.Notifier {
	if !enabled {
		return nil
	}
	if a.deps.Notifier != nil {
		return a.deps.Notifier
	}
	return notify.New()
}

func (a *App) newIssueTracker(projectConfig config.Config) (tracker.Tracker, error) {
	if projectConfig.Tracker.Issues == config.TrackerGitHub {
		var ghRunner tracker.GHRunner
		if a.deps.GH != nil {
			ghRunner = a.deps.GH(a.originRoot)
		}
		return tracker.NewGitHub(ghRunner)
	}
	if projectConfig.Tracker.Issues == config.TrackerGitLab {
		var glabRunner tracker.GLabRunner
		if a.deps.GLab != nil {
			glabRunner = a.deps.GLab(a.originRoot)
		}
		return tracker.NewGitLab(glabRunner)
	}
	return tracker.NewLocal(a.originRoot, "")
}
