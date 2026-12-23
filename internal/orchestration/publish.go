package orchestration

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/verdict"
)

type publicationGateVerification struct {
	// Approved Runs reach publication only after a green Gate attempt.
	ran      bool
	feedback gateAttemptFeedback
}

type publicationVerification struct {
	gates                publicationGateVerification
	evidence             string
	evidenceImages       []tracker.PullRequestEvidenceImage
	evidenceImageNotices []string
	evidenceRecorded     bool
	evidenceUnavailable  bool
}

func publishApprovedImplement(
	ctx context.Context,
	options ImplementOptions,
	setup implementSetup,
	summary implementSummary,
	runState *runStateTracker,
) (runrecord.Publication, []string, []string) {
	var notices []string
	attachmentNotices := append([]string(nil), summary.verification.evidenceImageNotices...)
	notices = append(notices, attachmentNotices...)
	spans := newActivitySpanContext(options, runState, summary.iterations)
	hasChanges, commitNotice, commitErr := commitApprovedImplementationWithActivity(ctx, options, setup, spans)
	if commitNotice != "" {
		notices = append(notices, commitNotice)
	}
	if commitErr != nil {
		return failedPublication(runrecord.PublicationStepCommit, commitErr), notices, attachmentNotices
	}
	if !hasChanges {
		return runrecord.Publication{Status: runrecord.PublicationSkipped}, notices, attachmentNotices
	}
	if err := pushApprovedImplementationWithActivity(ctx, options, setup, spans); err != nil {
		return failedPublication(runrecord.PublicationStepPush, err), notices, attachmentNotices
	}
	publication, notices := openApprovedPullRequestWithActivity(ctx, options, setup, summary, spans, notices)
	if publication.Status != runrecord.PublicationPublished {
		return publication, notices, attachmentNotices
	}
	attachmentFailures := attachPullRequestEvidence(
		ctx,
		options.IssueTracker,
		publication.URL,
		summary.verification.evidenceImages,
	)
	attachmentNotices = append(attachmentNotices, attachmentFailures...)
	notices = append(notices, attachmentFailures...)
	return publication, notices, attachmentNotices
}

func commitApprovedImplementationWithActivity(
	ctx context.Context,
	options ImplementOptions,
	setup implementSetup,
	spans activitySpanContext,
) (bool, string, error) {
	var hasChanges bool
	var notice string
	err := spans.runWithDetails(
		ctx, runrecord.Committing, "approved — committing",
		func() (string, error) {
			if isPublicationRecovery(options.Recovery) {
				committed, err := approvedCommitExists(ctx, setup)
				if err != nil {
					return "", err
				}
				if committed {
					hasChanges = true
					return committedRevisionDetails(ctx, setup.git), nil
				}
			}
			var stagingErr error
			hasChanges, stagingErr = stageApprovedImplementation(ctx, setup)
			if stagingErr != nil || !hasChanges {
				return "", stagingErr
			}
			message, messageErr := implementationCommitMessage(options, setup.branch)
			if messageErr != nil {
				return "", messageErr
			}
			var commitErr error
			notice, commitErr = commitApprovedImplementation(ctx, options, setup, message)
			if commitErr != nil {
				return "", fmt.Errorf("commit approved implementation: %w", commitErr)
			}
			return committedRevisionDetails(ctx, setup.git), nil
		},
	)
	return hasChanges, notice, err
}

func pushApprovedImplementationWithActivity(
	ctx context.Context,
	options ImplementOptions,
	setup implementSetup,
	spans activitySpanContext,
) error {
	return spans.runWithDetails(
		ctx, runrecord.Pushing, "approved — pushing",
		func() (string, error) {
			if isPublicationRecovery(options.Recovery) {
				pushed, err := approvedCommitIsOnRemote(ctx, setup)
				if err != nil {
					return err.Error(), err
				}
				if pushed {
					return "", nil
				}
			}
			output, err := setup.git.Run(ctx, "push", "-u", "origin", setup.branch)
			if err != nil {
				details := pushFailureDetails(output, err)
				return details, fmt.Errorf("push implementation branch %q: %w", setup.branch, err)
			}
			return "", nil
		},
	)
}

func approvedCommitExists(ctx context.Context, setup implementSetup) (bool, error) {
	commit, err := setup.git.Run(ctx, "rev-list", "--max-count=1", setup.branchPoint+"..HEAD")
	if err != nil {
		return false, fmt.Errorf("check approved implementation commit: %w", err)
	}
	return strings.TrimSpace(commit) != "", nil
}

func approvedCommitIsOnRemote(ctx context.Context, setup implementSetup) (bool, error) {
	remote, err := setup.git.Run(ctx, "ls-remote", "--heads", "origin", setup.branch)
	if err != nil {
		return false, fmt.Errorf("check remote implementation branch %q: %w", setup.branch, err)
	}
	remoteFields := strings.Fields(remote)
	if len(remoteFields) == 0 {
		return false, nil
	}
	head, err := approvedCommitHead(ctx, setup.git)
	if err != nil {
		return false, fmt.Errorf("check approved implementation commit: %w", err)
	}
	if remoteFields[0] == head {
		return true, nil
	}
	if _, err := setup.git.Run(ctx, "fetch", "origin", setup.branch); err != nil {
		return false, fmt.Errorf("check remote implementation branch %q: fetch: %w", setup.branch, err)
	}
	_, err = setup.git.Run(ctx, "merge-base", "--is-ancestor", "HEAD", "FETCH_HEAD")
	if err == nil {
		return true, nil
	}
	if isGitExitCode(err, 1) {
		return false, nil
	}
	return false, fmt.Errorf("check remote implementation branch %q ancestry: %w", setup.branch, err)
}

func approvedCommitHead(ctx context.Context, git GitRunner) (string, error) {
	head, err := git.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(head), nil
}

func isGitExitCode(err error, exitCode int) bool {
	var exitError interface{ ExitCode() int }
	return errors.As(err, &exitError) && exitError.ExitCode() == exitCode
}

func pushFailureDetails(output string, err error) string {
	details := strings.TrimSpace(output)
	if details != "" {
		details += "\n"
	}
	return details + err.Error()
}

func openApprovedPullRequestWithActivity(
	ctx context.Context,
	options ImplementOptions,
	setup implementSetup,
	summary implementSummary,
	spans activitySpanContext,
	notices []string,
) (runrecord.Publication, []string) {
	var publication runrecord.Publication
	openingErr := spans.runWithDetails(
		ctx, runrecord.Publishing, "approved — opening PR",
		func() (string, error) {
			pullRequest, notice := commitgenPullRequest(ctx, options, setup, summary)
			if notice != "" {
				notices = append(notices, notice)
			}
			pullRequestURL, err := createDraftPullRequest(ctx, options, pullRequest)
			if err != nil {
				return err.Error(), err
			}
			publication = runrecord.Publication{Status: runrecord.PublicationPublished, URL: pullRequestURL}
			return pullRequestURL, nil
		},
	)
	if openingErr != nil {
		return failedPublication(runrecord.PublicationStepPullRequest, openingErr), notices
	}
	return publication, notices
}

func committedRevisionDetails(ctx context.Context, git GitRunner) string {
	sha, err := git.Run(ctx, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(sha) == "" {
		return ""
	}
	message, messageErr := git.Run(ctx, "show", "-s", "--format=%B", "HEAD")
	if messageErr != nil {
		return "Commit SHA: " + strings.TrimSpace(sha)
	}
	return "Commit SHA: " + strings.TrimSpace(sha) + "\nCommit message:\n" + strings.TrimSpace(message)
}

func stageApprovedImplementation(ctx context.Context, setup implementSetup) (bool, error) {
	if _, err := setup.git.Run(ctx, "add", "-A"); err != nil {
		return false, fmt.Errorf("stage approved implementation: %w", err)
	}
	changedPaths, err := setup.git.Run(ctx, "diff", "--cached", "--name-only", setup.branchPoint)
	if err != nil {
		return false, fmt.Errorf("check approved implementation diff: %w", err)
	}
	return strings.TrimSpace(changedPaths) != "", nil
}

func createDraftPullRequest(
	ctx context.Context,
	options ImplementOptions,
	request tracker.PullRequest,
) (string, error) {
	publisher, ok := options.IssueTracker.(tracker.PullRequestCreator)
	if !ok {
		return "", fmt.Errorf("create pull request: Tracker cannot create pull requests")
	}
	pullRequestURL, err := publisher.CreatePullRequest(ctx, request)
	if err != nil {
		return "", fmt.Errorf("create draft pull request: %w", err)
	}
	pullRequestURL = strings.TrimSpace(pullRequestURL)
	if pullRequestURL == "" {
		return "", errors.New("create draft pull request: tracker returned an empty URL")
	}
	return pullRequestURL, nil
}

func attachPullRequestEvidence(
	ctx context.Context,
	issueTracker tracker.Tracker,
	pullRequestURL string,
	images []tracker.PullRequestEvidenceImage,
) []string {
	if len(images) == 0 {
		return nil
	}

	attacher, ok := issueTracker.(tracker.PullRequestEvidenceAttacher)
	if !ok {
		var notices []string
		attachmentError := errors.New("tracker does not support pull request Evidence attachments")
		for _, image := range images {
			notices = append(notices, formatPullRequestEvidenceNotice(image, attachmentError))
		}
		return notices
	}

	var notices []string
	for _, image := range images {
		if err := attacher.AttachPullRequestEvidence(ctx, pullRequestURL, image); err != nil {
			notices = append(notices, formatPullRequestEvidenceNotice(image, err))
		}
	}
	return notices
}

func formatPullRequestEvidenceNotice(image tracker.PullRequestEvidenceImage, reason error) string {
	return fmt.Sprintf("Could not attach PR-worthy Evidence image %q (%s): %v", image.Alt, image.Path, reason)
}

func commitApprovedImplementation(
	ctx context.Context,
	options ImplementOptions,
	setup implementSetup,
	fallbackMessage string,
) (string, error) {
	if options.Commitgen == nil || !options.Commitgen.Available() {
		if _, commitErr := setup.git.Run(ctx, "commit", "-m", fallbackMessage); commitErr != nil {
			return "commitgen unavailable; used fallback commit message", commitErr
		}
		return "commitgen unavailable; used fallback commit message", nil
	}

	snapshot, err := snapshotStagedPublication(ctx, setup.git)
	if err != nil {
		return "", err
	}

	args := []string{"--agent", "--context", fmt.Sprintf("Ticket #%d: %s", options.Ticket.Number, options.Ticket.Title)}
	args = commitgenLanguageArguments(args, options.ProjectConfig.Publish.Language)
	_, commandErr := options.Commitgen.Run(ctx, options.WorkRoot, args...)
	completeCommit, headMoved, verifyErr := commitgenCreatedOneCompleteCommit(ctx, setup.git, snapshot.head, snapshot.tree)
	if commandErr == nil && verifyErr == nil && completeCommit {
		return "", nil
	}

	reason := commitgenFallbackNotice(commandErr, verifyErr, headMoved)
	return fallbackPublicationCommit(ctx, setup, snapshot.head, snapshot.tree, fallbackMessage, reason)
}

type stagedPublicationSnapshot struct {
	head string
	tree string
}

func snapshotStagedPublication(ctx context.Context, git GitRunner) (stagedPublicationSnapshot, error) {
	head, err := git.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return stagedPublicationSnapshot{}, fmt.Errorf("record HEAD before commitgen: %w", err)
	}
	head = strings.TrimSpace(head)
	if head == "" {
		return stagedPublicationSnapshot{}, errors.New("record HEAD before commitgen: git returned an empty ref")
	}
	tree, err := git.Run(ctx, "write-tree")
	if err != nil {
		return stagedPublicationSnapshot{}, fmt.Errorf("record staged implementation tree before commitgen: %w", err)
	}
	tree = strings.TrimSpace(tree)
	if tree == "" {
		return stagedPublicationSnapshot{}, errors.New("record staged implementation tree before commitgen: git returned an empty tree")
	}
	return stagedPublicationSnapshot{head: head, tree: tree}, nil
}

func commitgenFallbackNotice(commandErr, verifyErr error, headMoved bool) string {
	switch {
	case commandErr != nil:
		return fmt.Sprintf("commitgen failed; used fallback commit message: %v", commandErr)
	case verifyErr != nil:
		return "commitgen commit could not be verified; used fallback commit message"
	case headMoved:
		return "commitgen did not create one complete commit; used fallback commit message"
	default:
		return "commitgen left HEAD unchanged; used fallback commit message"
	}
}

func commitgenCreatedOneCompleteCommit(
	ctx context.Context,
	git GitRunner,
	headBefore string,
	stagedTree string,
) (bool, bool, error) {
	headAfter, err := git.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return false, false, err
	}
	headAfter = strings.TrimSpace(headAfter)
	if headAfter == headBefore {
		return false, false, nil
	}
	parents, err := git.Run(ctx, "rev-list", "--parents", "-n", "1", "HEAD")
	if err != nil {
		return false, true, fmt.Errorf("inspect commit parents: %w", err)
	}
	tree, err := git.Run(ctx, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return false, true, err
	}
	parentFields := strings.Fields(parents)
	completeCommit := len(parentFields) == 2 && parentFields[0] == headAfter &&
		parentFields[1] == headBefore && strings.TrimSpace(tree) == stagedTree
	return completeCommit, true, nil
}

func fallbackPublicationCommit(
	ctx context.Context,
	setup implementSetup,
	headBefore string,
	stagedTree string,
	fallbackMessage string,
	reason string,
) (string, error) {
	if _, err := setup.git.Run(ctx, "reset", "--soft", headBefore); err != nil {
		return reason, fmt.Errorf("restore HEAD after commitgen failure: %w", err)
	}
	if _, err := setup.git.Run(ctx, "read-tree", stagedTree); err != nil {
		return reason, fmt.Errorf("restore staged implementation after commitgen failure: %w", err)
	}
	if _, err := setup.git.Run(ctx, "commit", "-m", fallbackMessage); err != nil {
		return reason, err
	}
	return reason, nil
}

func commitgenPullRequest(
	ctx context.Context,
	options ImplementOptions,
	setup implementSetup,
	summary implementSummary,
) (tracker.PullRequest, string) {
	fallback := tracker.PullRequest{
		Title: options.Ticket.Title,
		Body:  pullRequestBody(options.Ticket.Number, summary),
		Head:  setup.branch,
		Base:  setup.baseBranch,
	}
	if options.Commitgen == nil || !options.Commitgen.Available() {
		return fallback, "commitgen unavailable; used fallback pull request text"
	}

	base := strings.TrimSpace(setup.baseBranch)
	var err error
	if base == "" {
		resolver, ok := options.IssueTracker.(tracker.PullRequestBaseResolver)
		if !ok {
			return fallback, "forge default branch unavailable; used fallback pull request text"
		}
		base, err = resolver.DefaultPullRequestBase(ctx)
		if err != nil || strings.TrimSpace(base) == "" {
			return fallback, "forge default branch unavailable; used fallback pull request text"
		}
		base = strings.TrimSpace(base)
	}

	args := []string{"pr", "--agent", "--base", base, "--head", setup.branch}
	args = commitgenLanguageArguments(args, options.ProjectConfig.Publish.Language)
	output, err := options.Commitgen.Run(ctx, options.WorkRoot, args...)
	if err != nil {
		return pullRequestWithBase(fallback, base), fmt.Sprintf("commitgen pr failed; used fallback pull request text: %v", err)
	}
	title, description, ok := parseCommitgenPullRequest(output)
	if !ok {
		return pullRequestWithBase(fallback, base), "commitgen pr printed no usable title; used fallback pull request text"
	}

	description = ensureClosingReference(description, options.Ticket.Number)
	description = appendVerificationSection(description, summary.verification)
	return tracker.PullRequest{
		Title: title,
		Body:  insertNitFindingsInVerification(description, summary.nits),
		Head:  setup.branch,
		Base:  base,
	}, ""
}

func commitgenLanguageArguments(args []string, language string) []string {
	language = strings.TrimSpace(language)
	if language == "" {
		return args
	}
	return append(args, "--language", language)
}

func pullRequestWithBase(request tracker.PullRequest, base string) tracker.PullRequest {
	request.Base = base
	return request
}

func parseCommitgenPullRequest(output string) (string, string, bool) {
	lines := strings.Split(normalizeLineEndings(output), "\n")
	for index, line := range lines {
		title := strings.TrimSpace(line)
		if title == "" {
			continue
		}
		for _, prefix := range []string{"Title:", "Titulo:", "Título:"} {
			if strings.HasPrefix(title, prefix) {
				title = strings.TrimSpace(strings.TrimPrefix(title, prefix))
				break
			}
		}
		if title == "" {
			return "", "", false
		}
		return title, strings.TrimSpace(strings.Join(lines[index+1:], "\n")), true
	}
	return "", "", false
}

func ensureClosingReference(description string, ticketNumber int) string {
	reference := fmt.Sprintf("Closes #%d", ticketNumber)
	first := closingReferenceIndex(description, reference, 0)
	if first < 0 {
		if description == "" {
			return reference
		}
		return description + "\n\n" + reference
	}
	suffix := description[first+len(reference):]
	var clean strings.Builder
	clean.WriteString(description[:first+len(reference)])
	position := 0
	for {
		duplicate := closingReferenceIndex(suffix, reference, position)
		if duplicate < 0 {
			clean.WriteString(suffix[position:])
			return strings.TrimSpace(clean.String())
		}
		clean.WriteString(suffix[position:duplicate])
		position = duplicate + len(reference)
	}
}

func closingReferenceIndex(description, reference string, start int) int {
	for start < len(description) {
		match := strings.Index(description[start:], reference)
		if match < 0 {
			return -1
		}
		index := start + match
		after := index + len(reference)
		if after == len(description) || description[after] < '0' || description[after] > '9' {
			return index
		}
		start = after
	}
	return -1
}

func insertNitFindingsInVerification(description string, nits []verdict.Finding) string {
	if len(nits) == 0 {
		return strings.TrimSpace(description)
	}
	description = strings.TrimSpace(description)
	end, found := verificationSectionEnd(description)
	if !found {
		return appendNitFindingsAtEnd(description, nits)
	}
	prefix := strings.TrimSpace(description[:end])
	suffix := strings.TrimSpace(description[end:])
	body := prefix + "\n\n" + renderNitFindings(nits)
	if suffix != "" {
		body += "\n\n" + suffix
	}
	return body
}

func appendNitFindingsAtEnd(description string, nits []verdict.Finding) string {
	findings := renderNitFindings(nits)
	if description == "" {
		return findings
	}
	return description + "\n\n" + findings
}

func renderNitFindings(nits []verdict.Finding) string {
	var findings strings.Builder
	findings.WriteString("### Non-blocking findings (accepted)\n\n")
	for index, finding := range nits {
		if index > 0 {
			findings.WriteByte('\n')
		}
		if strings.TrimSpace(finding.Location) == "" {
			fmt.Fprintf(&findings, "- %s", finding.Issue)
			continue
		}
		fmt.Fprintf(&findings, "- `%s` — %s", finding.Location, finding.Issue)
	}
	return findings.String()
}

func appendVerificationSection(description string, verification publicationVerification) string {
	description = strings.TrimSpace(description)
	section := verificationSectionContents(verification)
	if description == "" {
		return "## Verification\n\n" + section
	}
	end, found := verificationSectionEnd(description)
	if !found {
		return description + "\n\n## Verification\n\n" + section
	}
	prefix := strings.TrimSpace(description[:end])
	suffix := strings.TrimSpace(description[end:])
	description = prefix + "\n\n" + section
	if suffix != "" {
		description += "\n\n" + suffix
	}
	return description
}

func verificationSectionContents(verification publicationVerification) string {
	var section strings.Builder
	writeGateVerification(&section, verification.gates)
	writeEvidenceVerification(&section, verification)
	return strings.TrimSpace(section.String())
}

func verificationSectionEnd(description string) (int, bool) {
	lines := strings.SplitAfter(description, "\n")
	offset := 0
	sectionStart := -1
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		level, heading := verificationMarkdownHeading(trimmed)
		if isInitialVerificationHeading(level, heading, sectionStart) {
			sectionStart = offset + len(line)
		} else if isVerificationSectionBoundary(level, heading, sectionStart) {
			return offset, true
		}
		offset += len(line)
	}
	if sectionStart < 0 {
		return 0, false
	}
	return len(description), true
}

func isInitialVerificationHeading(level int, heading string, sectionStart int) bool {
	return sectionStart < 0 && level == 2 && heading != "" && strings.EqualFold(heading, "Verification")
}

func isVerificationSectionBoundary(level int, heading string, sectionStart int) bool {
	return sectionStart >= 0 && heading != "" && level <= 2
}

func verificationMarkdownHeading(line string) (int, string) {
	trimmed := strings.TrimSpace(line)
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || (len(trimmed) > level && trimmed[level] != ' ') {
		return 0, ""
	}
	heading := strings.TrimSpace(trimmed[level:])
	heading = strings.TrimSpace(strings.TrimRight(heading, "#"))
	return level, heading
}

func writeGateVerification(section *strings.Builder, verification publicationGateVerification) {
	if !verification.ran {
		section.WriteString("Gates: none (no Gate ran).\n\n")
		return
	}
	results := verification.feedback.results
	if !verification.feedback.resultsAvailable || len(results) == 0 {
		section.WriteString("Gate: overall PASS (per-Gate results unavailable).\n\n")
		return
	}
	section.WriteString("Gates:\n")
	for _, result := range results {
		fmt.Fprintf(section, "- %s: %s\n", result.Name, result.Result)
	}
	section.WriteByte('\n')
}

func writeEvidenceVerification(section *strings.Builder, verification publicationVerification) {
	if verification.evidenceUnavailable {
		section.WriteString("Evidence: unavailable (evidence.md could not be read).\n")
		return
	}
	if !verification.evidenceRecorded {
		section.WriteString("Evidence: none (no evidence.md was recorded).\n")
		return
	}
	fmt.Fprintf(section, "Evidence summary:\n\n%s\n", verification.evidence)
}

func failedPublication(step runrecord.PublicationStep, err error) runrecord.Publication {
	return runrecord.Publication{Status: runrecord.PublicationFailed, Step: step, Error: err.Error()}
}

func implementationCommitMessage(options ImplementOptions, branch string) (string, error) {
	branchType, _, ok := strings.Cut(branch, "/")
	if !ok || branchType == "" {
		return "", fmt.Errorf("create implementation commit: branch %q has no conventional type", branch)
	}
	return fmt.Sprintf("%s: %s (#%d)", branchType, options.Ticket.Title, options.Ticket.Number), nil
}

func publicationCommands(
	step runrecord.PublicationStep,
	options ImplementOptions,
	setup implementSetup,
	summary implementSummary,
) []string {
	commands := []string{"git push -u origin " + shellArgument(setup.branch), pullRequestCommand(options, setup, summary)}
	if step == runrecord.PublicationStepCommit {
		message, err := implementationCommitMessage(options, setup.branch)
		if err != nil {
			message = fmt.Sprintf("implement: %s (#%d)", options.Ticket.Title, options.Ticket.Number)
		}
		commands = append([]string{"git add -A", "git commit -m " + shellQuote(message)}, commands...)
	}
	if step == runrecord.PublicationStepPullRequest {
		return commands[len(commands)-1:]
	}
	if step == runrecord.PublicationStepPush {
		return commands
	}
	if step == runrecord.PublicationStepCommit {
		return commands
	}
	return nil
}

func pullRequestCommand(options ImplementOptions, setup implementSetup, summary implementSummary) string {
	publisher, ok := options.IssueTracker.(tracker.PullRequestCreator)
	if !ok {
		return ""
	}
	request := tracker.PullRequest{
		Title: options.Ticket.Title, Body: pullRequestBody(options.Ticket.Number, summary),
		Head: setup.branch, Base: setup.baseBranch,
	}
	return shellCommand(publisher.CreatePullRequestCommand(request))
}

func shellCommand(arguments []string) string {
	quotedArguments := make([]string, 0, len(arguments))
	for _, argument := range arguments {
		quotedArguments = append(quotedArguments, shellArgument(argument))
	}
	return strings.Join(quotedArguments, " ")
}

func formatPublicationFailure(publication runrecord.Publication, commands []string) string {
	var report strings.Builder
	fmt.Fprintf(&report, "publication failed during %s: %s\nManual commands to finish publication:\n", publication.Step, publication.Error)
	for _, command := range commands {
		fmt.Fprintf(&report, "  %s\n", command)
	}
	return strings.TrimRight(report.String(), "\n")
}

func shellArgument(value string) string {
	if value != "" && strings.Trim(value, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._/-") == "" {
		return value
	}
	return shellQuote(value)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func pullRequestBody(ticketNumber int, summary implementSummary) string {
	body := fmt.Sprintf("Closes #%d\n\n%s", ticketNumber, summary.final.Summary)
	body = ensureClosingReference(body, ticketNumber)
	body = appendVerificationSection(body, summary.verification)
	return insertNitFindingsInVerification(body, summary.nits)
}
