// Package evidence reads and summarizes recorded Evidence for publication.
package evidence

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/igorrochap/syl/internal/tracker"
)

var (
	markdownImagePattern    = regexp.MustCompile(`!\[([^\]]*)\](?:\([^)]*\)|\s*\[[^]]*\])?`)
	htmlImagePattern        = regexp.MustCompile(`(?is)<img\b[^>]*>`)
	prWorthyImagePattern    = regexp.MustCompile(`(?i)!\[([^\]]*)\]\(\s*(?:<([^>]+)>|([^\s)]+))(?:\s+(?:"[^"]*"|'[^']*'))?\s*\)\s*(?:[-–—:]\s*)?(?:\(\s*)?PR-worthy\b(?:\s*\))?`)
	evidenceListItemPattern = regexp.MustCompile(`^(?:[-*+] |[0-9]+[.)] )`)
)

func normalizeEvidenceLineEndings(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\r", "\n")
}

func formatEvidenceImageNotice(image tracker.PullRequestEvidenceImage, reason error) string {
	return fmt.Sprintf("Could not attach PR-worthy Evidence image %q (%s): %v", image.Alt, image.Path, reason)
}

// Read returns the summary, PR-worthy images, image notices, and recorded status for Evidence in directory.
func Read(directory string) (summary string, images []tracker.PullRequestEvidenceImage, imageNotices []string, recorded bool, err error) {
	contents, err := os.ReadFile(filepath.Join(directory, "evidence.md"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil, nil, false, nil
		}
		return "", nil, nil, false, fmt.Errorf("read evidence.md: %w", err)
	}
	images, imageNotices = prWorthyEvidenceImages(directory, string(contents))
	summary = summarizeEvidenceText(string(contents))
	files := referencedLocalEvidenceFiles(directory, string(contents), images)
	if len(files) > 0 {
		summary += "\nLocal-only supporting files (in the Run record, not attached to this PR): " + formatEvidenceFileList(files) + "."
	}
	return summary, images, imageNotices, true, nil
}

func referencedLocalEvidenceFiles(directory, contents string, images []tracker.PullRequestEvidenceImage) []string {
	attached := make(map[string]bool, len(images))
	for _, image := range images {
		if relative, err := filepath.Rel(directory, image.Path); err == nil {
			attached[filepath.ToSlash(relative)] = true
		}
	}
	var files []string
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !entry.Type().IsRegular() {
			return nil
		}
		relative, err := filepath.Rel(directory, path)
		if err != nil {
			return nil
		}
		relative = filepath.ToSlash(relative)
		if relative == "evidence.md" || attached[relative] {
			return nil
		}
		appendReferencedEvidenceFile(&files, contents, relative)
		return nil
	})
	if err != nil {
		// The Evidence summary is still useful when local file discovery fails; the note is best-effort.
		return nil
	}
	sort.Strings(files)
	return files
}

func appendReferencedEvidenceFile(files *[]string, contents, relative string) {
	if evidenceMentionsFile(contents, relative, true) || evidenceMentionsFile(contents, filepath.Base(relative), false) {
		*files = append(*files, relative)
	}
}

func evidenceMentionsFile(contents, name string, slashIsNameChar bool) bool {
	for offset := 0; ; {
		index := strings.Index(contents[offset:], name)
		if index < 0 {
			return false
		}
		start, end := offset+index, offset+index+len(name)
		before, _ := utf8.DecodeLastRuneInString(contents[:start])
		after, _ := utf8.DecodeRuneInString(contents[end:])
		if (start == 0 || !isEvidenceFileNameChar(before, slashIsNameChar)) &&
			(end == len(contents) || !isEvidenceFileNameChar(after, slashIsNameChar)) {
			return true
		}
		offset = end
		if offset >= len(contents) {
			return false
		}
	}
}

func isEvidenceFileNameChar(char rune, slashIsNameChar bool) bool {
	return unicode.IsLetter(char) || unicode.IsDigit(char) || strings.ContainsRune("_-", char) ||
		(slashIsNameChar && char == '/')
}

func formatEvidenceFileList(files []string) string {
	formatted := make([]string, len(files))
	for index, file := range files {
		formatted[index] = "`" + file + "`"
	}
	return strings.Join(formatted, ", ")
}

func prWorthyEvidenceImages(directory, contents string) ([]tracker.PullRequestEvidenceImage, []string) {
	var (
		images  []tracker.PullRequestEvidenceImage
		notices []string
	)
	insideCodeBlock := false
	for _, line := range strings.Split(normalizeEvidenceLineEndings(contents), "\n") {
		trimmed := strings.TrimSpace(line)
		if isCodeFenceDelimiter(trimmed) {
			insideCodeBlock = !insideCodeBlock
			continue
		}
		if insideCodeBlock {
			continue
		}
		for _, match := range prWorthyImagePattern.FindAllStringSubmatch(line, -1) {
			source := evidenceImageSource(match)
			alt := strings.TrimSpace(match[1])
			if alt == "" {
				alt = filepath.Base(source)
			}
			path, err := localEvidenceImagePath(directory, source)
			if err != nil {
				notices = append(notices, formatEvidenceImageNotice(
					tracker.PullRequestEvidenceImage{Path: source, Alt: alt},
					err,
				))
				continue
			}
			images = append(images, tracker.PullRequestEvidenceImage{Path: path, Alt: alt})
		}
	}
	return images, notices
}

func isCodeFenceDelimiter(line string) bool {
	return strings.HasPrefix(line, "```")
}

func evidenceImageSource(match []string) string {
	if match[2] != "" {
		return match[2]
	}
	return match[3]
}

func localEvidenceImagePath(directory, source string) (string, error) {
	path, err := parseLocalEvidenceImagePath(source)
	if err != nil {
		return "", err
	}
	absoluteEvidenceDirectory, err := filepath.Abs(directory)
	if err != nil {
		return "", fmt.Errorf("resolve Evidence directory: %w", err)
	}
	absoluteImagePath, err := filepath.Abs(filepath.Join(absoluteEvidenceDirectory, path))
	if err != nil {
		return "", fmt.Errorf("resolve PR-worthy Evidence image path %q: %w", source, err)
	}
	insideEvidenceDirectory, err := isWithinEvidenceDirectory(absoluteEvidenceDirectory, absoluteImagePath)
	if err != nil {
		return "", fmt.Errorf("check PR-worthy Evidence image path %q: %w", source, err)
	}
	if !insideEvidenceDirectory {
		return "", fmt.Errorf("PR-worthy Evidence image path %q escapes the Evidence directory", source)
	}
	if err := requireEvidenceImageInDirectory(absoluteEvidenceDirectory, absoluteImagePath, source); err != nil {
		return "", err
	}
	if err := validateEvidenceImage(absoluteImagePath); err != nil {
		return "", err
	}
	return absoluteImagePath, nil
}

func parseLocalEvidenceImagePath(source string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(source))
	if err != nil {
		return "", fmt.Errorf("parse PR-worthy Evidence image path %q: %w", source, err)
	}
	isRemoteReference := parsed.Scheme != "" || parsed.Host != "" || parsed.RawQuery != ""
	if isRemoteReference {
		return "", fmt.Errorf("PR-worthy Evidence image path %q is not a local Evidence file", source)
	}
	if parsed.Fragment != "" {
		return "", fmt.Errorf("PR-worthy Evidence image path %q contains # and cannot be attached safely", source)
	}
	path := filepath.FromSlash(parsed.Path)
	if path == "" {
		return "", errors.New("PR-worthy Evidence image link has an empty path")
	}
	if filepath.IsAbs(path) {
		return "", fmt.Errorf("PR-worthy Evidence image path %q must be relative to the Evidence directory", source)
	}
	return path, nil
}

func requireEvidenceImageInDirectory(evidenceDirectory, imagePath, source string) error {
	resolvedEvidenceDirectory, err := filepath.EvalSymlinks(evidenceDirectory)
	if err != nil {
		return fmt.Errorf("resolve Evidence directory: %w", err)
	}
	resolvedImagePath, err := filepath.EvalSymlinks(imagePath)
	if err != nil {
		return fmt.Errorf("resolve PR-worthy Evidence image %q: %w", source, err)
	}
	insideEvidenceDirectory, err := isWithinEvidenceDirectory(resolvedEvidenceDirectory, resolvedImagePath)
	if err != nil {
		return fmt.Errorf("check resolved PR-worthy Evidence image path %q: %w", source, err)
	}
	if !insideEvidenceDirectory {
		return fmt.Errorf("PR-worthy Evidence image path %q resolves outside the Evidence directory", source)
	}
	return nil
}

func isWithinEvidenceDirectory(directory, path string) (bool, error) {
	relativePath, err := filepath.Rel(directory, path)
	if err != nil {
		return false, err
	}
	pathEscapesDirectory := relativePath == ".." || strings.HasPrefix(relativePath, ".."+string(filepath.Separator))
	return !pathEscapesDirectory, nil
}

func validateEvidenceImage(path string) error {
	fileInfo, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("inspect PR-worthy Evidence image %q: %w", path, err)
	}
	if !fileInfo.Mode().IsRegular() {
		return fmt.Errorf("PR-worthy Evidence image %q is not a regular file", path)
	}
	imageFile, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open PR-worthy Evidence image %q: %w", path, err)
	}
	header := make([]byte, 512)
	bytesRead, readErr := imageFile.Read(header)
	closeErr := imageFile.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return fmt.Errorf("read PR-worthy Evidence image %q: %w", path, readErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close PR-worthy Evidence image %q: %w", path, closeErr)
	}
	contentType := http.DetectContentType(header[:bytesRead])
	isSVG := strings.EqualFold(filepath.Ext(path), ".svg") && strings.Contains(strings.ToLower(string(header[:bytesRead])), "<svg")
	isImage := strings.HasPrefix(contentType, "image/") || isSVG
	if !isImage {
		return fmt.Errorf("PR-worthy Evidence file %q is not an image (detected %s)", path, contentType)
	}
	return nil
}

func summarizeEvidenceText(contents string) string {
	contents = normalizeEvidenceLineEndings(contents)
	contents = rewriteEvidenceLinks(contents)
	contents = markdownImagePattern.ReplaceAllStringFunc(contents, markdownImageSummary)
	contents = htmlImagePattern.ReplaceAllString(contents, "[Image omitted]")
	exercises := parseEvidenceExercises(contents)
	if len(exercises) == 0 {
		return summarizeUnstructuredEvidence(contents)
	}
	return summarizeEvidenceExercises(exercises)
}

type exercise struct {
	exercised string
	how       string
	observed  string
	outcome   string
}

type fieldKind uint8

const (
	fieldUnknown fieldKind = iota
	fieldExercised
	fieldHow
	fieldObserved
	fieldOutcome
)

var fieldNames = map[string]fieldKind{
	"what was exercised":   fieldExercised,
	"how it was exercised": fieldHow,
	"what was observed":    fieldObserved,
	"outcome":              fieldOutcome,
}

type exerciseParser struct {
	exercises             []exercise
	current               exercise
	currentField          fieldKind
	fence                 evidenceFenceState
	awaitingOutcomeReason bool
}

type evidenceTildeFence struct {
	length int
}

type evidenceFenceState struct {
	insideSummaryCode bool
	tildeFence        evidenceTildeFence
}

type evidenceFenceLine struct {
	summaryDelimiter  bool
	hiddenFromSummary bool
	insideTildeFence  bool
}

type evidenceReferenceDefinition struct {
	target   string
	local    bool
	lineFrom int
	lineTo   int
}

type evidenceLinkEdit struct {
	start int
	end   int
	text  string
}

func markdownImageSummary(match string) string {
	parts := markdownImagePattern.FindStringSubmatch(match)
	if len(parts) < 2 || strings.TrimSpace(parts[1]) == "" {
		return "[Image omitted]"
	}
	return "[Image omitted: " + strings.TrimSpace(parts[1]) + "]"
}

func rewriteEvidenceLinks(contents string) string {
	lines := strings.Split(contents, "\n")
	scanner := evidenceLinkScanner{
		definitions: make(map[string]evidenceReferenceDefinition, len(lines)/4),
	}
	lineOffset := 0
	for lineIndex, line := range lines {
		lineEnd := lineOffset + len(line)
		if lineIndex < len(lines)-1 {
			lineEnd++
		}
		scanner.scanLine(line, lineOffset, lineEnd)
		lineOffset = lineEnd
	}
	return applyEvidenceLinkEdits(contents, scanner.definitions, scanner.localDefinitions, scanner.links)
}

type evidenceLinkScanner struct {
	definitions      map[string]evidenceReferenceDefinition
	localDefinitions []evidenceReferenceDefinition
	links            []evidenceMarkdownLink
	fence            evidenceFenceState
	codeSpanLength   int
}

func (scanner *evidenceLinkScanner) scanLine(line string, lineStart, lineEnd int) {
	fenceLine := scanner.fence.consumeLine(line)
	if fenceLine.hiddenFromSummary {
		scanner.codeSpanLength = 0
		return
	}
	if fenceLine.insideTildeFence {
		scanner.links = append(scanner.links, scanEvidenceMarkdownLinks(line, lineStart, &scanner.codeSpanLength)...)
		scanner.codeSpanLength = 0
		return
	}
	if scanner.scanReferenceDefinition(line, lineStart, lineEnd) {
		return
	}
	scanner.links = append(scanner.links, scanEvidenceMarkdownLinks(line, lineStart, &scanner.codeSpanLength)...)
}

func (scanner *evidenceLinkScanner) scanReferenceDefinition(line string, lineStart, lineEnd int) bool {
	if scanner.codeSpanLength > 0 {
		return false
	}
	key, target, isDefinition := parseEvidenceReferenceDefinition(line)
	if !isDefinition {
		return false
	}
	recordEvidenceReferenceDefinition(scanner.definitions, &scanner.localDefinitions, key, target, lineStart, lineEnd)
	return true
}

func recordEvidenceReferenceDefinition(
	definitions map[string]evidenceReferenceDefinition,
	localDefinitions *[]evidenceReferenceDefinition,
	key, target string,
	lineFrom, lineTo int,
) {
	definition := evidenceReferenceDefinition{
		target: target, local: !hasHTTPOrHTTPSScheme(target),
		lineFrom: lineFrom, lineTo: lineTo,
	}
	if definition.local {
		*localDefinitions = append(*localDefinitions, definition)
	}
	if _, exists := definitions[key]; !exists {
		definitions[key] = definition
	}
}

func parseEvidenceReferenceDefinition(line string) (string, string, bool) {
	indent := len(line) - len(strings.TrimLeft(line, " "))
	if indent > 3 {
		return "", "", false
	}
	line = line[indent:]
	labelEnd, label, ok := evidenceBracketLabel(line, 0)
	if !ok || labelEnd >= len(line) || line[labelEnd] != ':' {
		return "", "", false
	}
	destination := strings.TrimSpace(line[labelEnd+1:])
	target, consumed, ok := parseEvidenceLinkDestination(destination)
	if !ok || label == "" || strings.TrimSpace(target) == "" {
		return "", "", false
	}
	title := strings.TrimSpace(destination[consumed:])
	if title != "" && !isEvidenceReferenceTitle(title) {
		return "", "", false
	}
	return normalizeEvidenceReferenceLabel(label), target, true
}

func isEvidenceReferenceTitle(title string) bool {
	return (strings.HasPrefix(title, "\"") && strings.HasSuffix(title, "\"")) ||
		(strings.HasPrefix(title, "'") && strings.HasSuffix(title, "'")) ||
		(strings.HasPrefix(title, "(") && strings.HasSuffix(title, ")"))
}

func scanEvidenceMarkdownLinks(line string, lineOffset int, codeSpanLength *int) []evidenceMarkdownLink {
	var links []evidenceMarkdownLink
	for position := 0; position < len(line); {
		if next, consumed := skipEvidenceCodeOrEscape(line, position, codeSpanLength); consumed {
			position = next
			continue
		}
		link, ok := parseMarkdownLink(line, position)
		if !ok {
			position++
			continue
		}
		if isMarkdownImageLink(line, position) {
			position = link.end
			continue
		}
		linkEnd := link.end
		link.start = lineOffset + position
		link.end += lineOffset
		links = append(links, link)
		position = linkEnd
	}
	return links
}

func skipEvidenceCodeOrEscape(line string, position int, codeSpanLength *int) (int, bool) {
	if *codeSpanLength > 0 {
		end, ok := evidenceCodeSpanClosingEnd(line, position, *codeSpanLength)
		if !ok {
			return len(line), true
		}
		*codeSpanLength = 0
		return end, true
	}
	if line[position] == '\\' && position+1 < len(line) {
		return position + 2, true
	}
	if line[position] != '`' {
		return position, false
	}
	length := evidenceBacktickRun(line, position)
	if end, ok := evidenceCodeSpanClosingEnd(line, position+length, length); ok {
		return end, true
	}
	*codeSpanLength = length
	return len(line), true
}

func isMarkdownImageLink(line string, position int) bool {
	return position > 0 && line[position] == '[' && line[position-1] == '!'
}

func applyEvidenceLinkEdits(
	contents string,
	definitions map[string]evidenceReferenceDefinition,
	localDefinitions []evidenceReferenceDefinition,
	links []evidenceMarkdownLink,
) string {
	var edits []evidenceLinkEdit
	for _, link := range links {
		if link.isReference {
			definition, exists := definitions[link.reference]
			if !exists || !definition.local {
				continue
			}
			edits = append(edits, evidenceLinkEdit{
				start: link.start, end: link.end, text: evidenceLinkLabel(link.label, definition.target),
			})
			continue
		}
		if hasHTTPOrHTTPSScheme(link.target) {
			continue
		}
		edits = append(edits, evidenceLinkEdit{
			start: link.start, end: link.end, text: evidenceLinkLabel(link.label, link.target),
		})
	}
	for _, definition := range localDefinitions {
		edits = append(edits, evidenceLinkEdit{start: definition.lineFrom, end: definition.lineTo})
	}
	return applyEvidenceEdits(contents, edits)
}

func applyEvidenceEdits(contents string, edits []evidenceLinkEdit) string {
	sort.Slice(edits, func(left, right int) bool {
		return edits[left].start < edits[right].start
	})
	var result strings.Builder
	position := 0
	for _, edit := range edits {
		if edit.start < position {
			continue
		}
		result.WriteString(contents[position:edit.start])
		result.WriteString(edit.text)
		position = edit.end
	}
	result.WriteString(contents[position:])
	return result.String()
}

type evidenceMarkdownLink struct {
	label       string
	target      string
	reference   string
	start       int
	end         int
	isReference bool
}

func parseMarkdownLink(line string, start int) (evidenceMarkdownLink, bool) {
	labelEnd, label, ok := evidenceBracketLabel(line, start)
	if !ok {
		return evidenceMarkdownLink{}, false
	}
	link := evidenceMarkdownLink{label: label, start: start}
	if labelEnd >= len(line) {
		return evidenceMarkdownLink{}, false
	}
	switch line[labelEnd] {
	case '(':
		target, consumed, ok := parseEvidenceLinkDestination(line[labelEnd+1:])
		if !ok {
			return evidenceMarkdownLink{}, false
		}
		closing, ok := evidenceInlineLinkEnd(line, labelEnd+1+consumed)
		if !ok {
			return evidenceMarkdownLink{}, false
		}
		link.target = target
		link.end = closing
	case '[':
		referenceEnd, reference, ok := evidenceBracketLabel(line, labelEnd)
		if !ok {
			return evidenceMarkdownLink{}, false
		}
		if reference == "" {
			reference = label
		}
		link.reference = normalizeEvidenceReferenceLabel(reference)
		link.end = referenceEnd
		link.isReference = true
	default:
		return evidenceMarkdownLink{}, false
	}
	return link, true
}

func evidenceBracketLabel(line string, start int) (int, string, bool) {
	if start >= len(line) || line[start] != '[' {
		return 0, "", false
	}
	depth := 1
	for position := start + 1; position < len(line); position++ {
		if line[position] == '\\' {
			position++
			continue
		}
		switch line[position] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return position + 1, line[start+1 : position], true
			}
		}
	}
	return 0, "", false
}

func parseEvidenceLinkDestination(text string) (string, int, bool) {
	leadingSpaces := len(text) - len(strings.TrimLeft(text, " \t"))
	text = text[leadingSpaces:]
	if len(text) > 0 && text[0] == '<' {
		return parseAngleEvidenceDestination(text, leadingSpaces)
	}
	return parseBareEvidenceDestination(text, leadingSpaces)
}

func parseAngleEvidenceDestination(text string, leadingSpaces int) (string, int, bool) {
	for position := 1; position < len(text); position++ {
		if text[position] == '\\' {
			position++
			continue
		}
		if text[position] == '>' {
			return text[1:position], leadingSpaces + position + 1, true
		}
	}
	return "", 0, false
}

func parseBareEvidenceDestination(text string, leadingSpaces int) (string, int, bool) {
	depth := 0
	for position := 0; position < len(text); position++ {
		if text[position] == '\\' {
			position++
			continue
		}
		switch text[position] {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return text[:position], leadingSpaces + position, true
			}
			depth--
		case ' ', '\t':
			if depth == 0 {
				return text[:position], leadingSpaces + position, true
			}
		}
	}
	return text, leadingSpaces + len(text), true
}

func evidenceInlineLinkEnd(line string, start int) (int, bool) {
	var quote byte
	depth := 0
	for position := start; position < len(line); position++ {
		if line[position] == '\\' {
			position++
			continue
		}
		if quote != 0 {
			if line[position] == quote {
				quote = 0
			}
			continue
		}
		switch line[position] {
		case '"', '\'':
			quote = line[position]
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return position + 1, true
			}
			depth--
		}
	}
	return 0, false
}

func evidenceBacktickRun(line string, start int) int {
	length := 1
	for start+length < len(line) && line[start+length] == '`' {
		length++
	}
	return length
}

func evidenceCodeSpanClosingEnd(line string, start, length int) (int, bool) {
	for position := start; position < len(line); position++ {
		if line[position] != '`' {
			continue
		}
		runLength := evidenceBacktickRun(line, position)
		if runLength == length {
			end := position + runLength
			return end, true
		}
		position += runLength - 1
	}
	return 0, false
}

func evidenceLinkLabel(label, target string) string {
	if strings.TrimSpace(label) != "" {
		return label
	}
	if strings.HasPrefix(target, "#") {
		return strings.TrimPrefix(target, "#")
	}
	parsed, err := url.Parse(target)
	if err == nil && parsed.Path != "" {
		target = parsed.Path
	}
	if target == "" {
		return ""
	}
	return path.Base(target)
}

func normalizeEvidenceReferenceLabel(label string) string {
	return strings.ToLower(strings.Join(strings.Fields(label), " "))
}

func hasHTTPOrHTTPSScheme(target string) bool {
	target = strings.ToLower(target)
	return strings.HasPrefix(target, "http:") || strings.HasPrefix(target, "https:")
}

func (fence *evidenceFenceState) consumeLine(line string) evidenceFenceLine {
	if isCodeFenceDelimiter(strings.TrimSpace(line)) {
		fence.insideSummaryCode = !fence.insideSummaryCode
		return evidenceFenceLine{summaryDelimiter: true, hiddenFromSummary: true}
	}
	if fence.insideSummaryCode {
		return evidenceFenceLine{hiddenFromSummary: true}
	}
	if !fence.tildeFence.consumeLine(line) {
		return evidenceFenceLine{}
	}
	return evidenceFenceLine{insideTildeFence: true}
}

func (fence *evidenceTildeFence) consumeLine(line string) bool {
	if fence.length > 0 {
		if fence.isClosingLine(line) {
			fence.length = 0
		}
		return true
	}
	delimiter, length, _, ok := markdownFenceMarker(line)
	if !ok || delimiter != '~' {
		return false
	}
	fence.length = length
	return true
}

func (fence evidenceTildeFence) isClosingLine(line string) bool {
	delimiter, length, remainder, ok := markdownFenceMarker(line)
	return ok && delimiter == '~' && length >= fence.length && strings.TrimSpace(remainder) == ""
}

func markdownFenceMarker(line string) (byte, int, string, bool) {
	indent := len(line) - len(strings.TrimLeft(line, " "))
	if indent > 3 || indent == len(line) {
		return 0, 0, "", false
	}
	delimiter := line[indent]
	if delimiter != '`' && delimiter != '~' {
		return 0, 0, "", false
	}
	length := 1
	for indent+length < len(line) && line[indent+length] == delimiter {
		length++
	}
	if length < 3 {
		return 0, 0, "", false
	}
	return delimiter, length, line[indent+length:], true
}

func parseEvidenceExercises(contents string) []exercise {
	parser := exerciseParser{}
	for _, line := range strings.Split(contents, "\n") {
		parser.addLine(line)
	}
	parser.flush()
	return parser.exercises
}

func (parser *exerciseParser) addLine(line string) {
	trimmed := strings.TrimSpace(line)
	fenceLine := parser.fence.consumeLine(line)
	if fenceLine.summaryDelimiter {
		parser.currentField = fieldUnknown
		parser.awaitingOutcomeReason = false
		return
	}
	if fenceLine.hiddenFromSummary {
		return
	}
	if parser.setFieldFromLine(trimmed) {
		return
	}
	if parser.consumeBlankOrHeading(trimmed) {
		return
	}
	if parser.appendOutcomeReason(trimmed) {
		return
	}
	appendEvidenceContinuation(&parser.current, parser.currentField, trimmed)
}

func (parser *exerciseParser) setFieldFromLine(line string) bool {
	field, value, found := parseField(line)
	if !found {
		return false
	}
	if field == fieldExercised && parser.current.exercised != "" {
		parser.flush()
	}
	setEvidenceField(&parser.current, field, value)
	parser.currentField = field
	parser.awaitingOutcomeReason = field == fieldOutcome && isNotExercisedOutcome(value)
	return true
}

func (parser *exerciseParser) consumeBlankOrHeading(line string) bool {
	if line == "" {
		return true
	}
	if !strings.HasPrefix(line, "#") {
		return false
	}
	if isEvidenceExerciseHeading(line) {
		parser.flush()
	}
	parser.currentField = fieldUnknown
	parser.awaitingOutcomeReason = false
	return true
}

func (parser *exerciseParser) appendOutcomeReason(line string) bool {
	if !parser.awaitingOutcomeReason {
		return false
	}
	value := strings.TrimSpace(strings.TrimLeft(line, "-* "))
	value = strings.TrimPrefix(strings.TrimPrefix(value, "Reason:"), "reason:")
	appendEvidenceContinuation(&parser.current, fieldOutcome, strings.TrimSpace(value))
	parser.awaitingOutcomeReason = false
	return true
}

func markdownHeadingLevel(line string) (int, string) {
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

func isEvidenceExerciseHeading(line string) bool {
	level, heading := markdownHeadingLevel(line)
	if level < 2 || heading == "" {
		return false
	}
	name, _, _ := strings.Cut(heading, ":")
	return strings.EqualFold(strings.TrimSpace(name), "Exercise")
}

func (parser *exerciseParser) flush() {
	if parser.current.hasDetails() {
		parser.exercises = append(parser.exercises, parser.current)
	}
	parser.current = exercise{}
	parser.currentField = fieldUnknown
	parser.awaitingOutcomeReason = false
}

func (exercise exercise) hasDetails() bool {
	return exercise.exercised != "" || exercise.how != "" || exercise.observed != "" || exercise.outcome != ""
}

func parseField(line string) (fieldKind, string, bool) {
	line = strings.TrimSpace(line)
	line = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(line, "- "), "* "))
	key, value, found := strings.Cut(line, ":")
	if !found {
		return fieldUnknown, "", false
	}
	rawKey := key
	key = strings.Trim(key, "*_ `")
	value = strings.TrimSpace(value)
	value = trimEvidenceLabelEmphasis(rawKey, value)
	field, found := fieldNames[strings.ToLower(key)]
	if !found {
		return fieldUnknown, "", false
	}
	return field, value, true
}

func trimEvidenceLabelEmphasis(rawKey, value string) string {
	for _, marker := range []string{"**", "__"} {
		if strings.HasPrefix(rawKey, marker) && !strings.HasSuffix(rawKey, marker) && strings.HasPrefix(value, marker) {
			return strings.TrimSpace(strings.TrimPrefix(value, marker))
		}
	}
	return value
}

func setEvidenceField(exercise *exercise, field fieldKind, value string) {
	if target := exercise.fieldValue(field); target != nil {
		*target = value
	}
}

func appendEvidenceContinuation(exercise *exercise, field fieldKind, value string) {
	if target := exercise.fieldValue(field); target != nil {
		separator := " "
		if evidenceListItemPattern.MatchString(value) {
			separator = "\n"
		}
		*target = joinEvidenceText(*target, value, separator)
	}
}

func (exercise *exercise) fieldValue(field fieldKind) *string {
	switch field {
	case fieldExercised:
		return &exercise.exercised
	case fieldHow:
		return &exercise.how
	case fieldObserved:
		return &exercise.observed
	case fieldOutcome:
		return &exercise.outcome
	default:
		return nil
	}
}

func isNotExercisedOutcome(value string) bool {
	return strings.EqualFold(strings.Trim(strings.TrimSpace(value), ".!"), "not exercised")
}

func joinEvidenceText(existing, next, separator string) string {
	if existing == "" {
		return next
	}
	return existing + separator + next
}

func formatEvidenceExercise(exercise exercise) string {
	fields := exerciseFields(exercise)
	lines := make([]string, 0, len(fields))
	for _, field := range fields {
		lines = appendEvidenceFieldLines(lines, field)
	}
	return strings.Join(lines, "\n")
}

func appendEvidenceFieldLines(lines []string, field evidenceSummaryField) []string {
	if field.value == "" {
		return lines
	}
	prefix, indent := "  - ", "    "
	if len(lines) == 0 {
		prefix, indent = "- ", "  "
	}
	valueLines := strings.Split(field.value, "\n")
	lines = append(lines, prefix+field.label+": "+valueLines[0])
	for _, valueLine := range valueLines[1:] {
		lines = append(lines, indent+valueLine)
	}
	return lines
}

type evidenceSummaryField struct{ label, value string }

func exerciseFields(exercise exercise) []evidenceSummaryField {
	return []evidenceSummaryField{
		{label: "Outcome", value: exercise.outcome},
		{label: "Exercised", value: exercise.exercised},
		{label: "How", value: exercise.how},
		{label: "Observed", value: exercise.observed},
	}
}

const exerciseOmissionMarker = "_N more exercise(s) omitted. The full Evidence is in the local Run record._"
const lineOmissionMarker = "_N more line(s) omitted. The full Evidence is in the local Run record._"

func omissionMarker(template string, count int) string {
	return strings.Replace(template, "N", strconv.Itoa(count), 1)
}

func appendWithinEvidenceBudget(kept []string, value string, budget int) ([]string, bool) {
	separator := summarySeparator(kept)
	if budget < separator+len([]rune(value)) {
		return kept, false
	}
	return append(kept, value), true
}

func summarizeEvidenceExercises(exercises []exercise) string {
	var kept []string
	used := 0
	for index, exercise := range exercises {
		rendered := formatEvidenceExercise(exercise)
		var fits bool
		kept, fits = appendWithinEvidenceBudget(kept, rendered, maxPublicationEvidenceSummaryRunes-used)
		if fits {
			used += summarySeparator(kept[:len(kept)-1]) + len([]rune(rendered))
			continue
		}
		if index == 0 {
			kept = append(kept, truncateFirstEvidenceExercise(exercise))
			index++
		}
		if index < len(exercises) {
			kept = append(kept, omissionMarker(exerciseOmissionMarker, len(exercises)-index))
		}
		break
	}
	return strings.Join(kept, "\n")
}

func truncateFirstEvidenceExercise(exercise exercise) string {
	lines, truncated := appendExerciseFieldsWithinBudget(exerciseFields(exercise))
	if truncated {
		lines = append(lines, "_Remaining fields of this exercise omitted._")
	}
	return strings.Join(lines, "\n")
}

func appendExerciseFieldsWithinBudget(fields []evidenceSummaryField) ([]string, bool) {
	var lines []string
	used := 0
	for index, field := range fields {
		firstLine := len(lines)
		lines = appendEvidenceFieldLines(lines, field)
		fieldLines := lines[firstLine:]
		lines = lines[:firstLine]
		for lineIndex, line := range fieldLines {
			remaining := maxPublicationEvidenceSummaryRunes - used - summarySeparator(lines)
			if len([]rune(line)) > remaining {
				tail := fieldLines[lineIndex+1:]
				omitted := len([]rune(strings.Join(tail, "\n"))) + summarySeparator(tail)
				label := ""
				if lineIndex == 0 {
					label = line[:strings.Index(line, ": ")+1]
				}
				cut := truncateEvidenceFieldWithOmitted(line, label, remaining, omitted)
				if cut == "" {
					return lines, true
				}
				return append(lines, cut), hasRemainingExerciseFields(fields[index+1:])
			}
			used += summarySeparator(lines) + len([]rune(line))
			lines = append(lines, line)
		}
	}
	return lines, false
}

func hasRemainingExerciseFields(fields []evidenceSummaryField) bool {
	for _, field := range fields {
		if field.value != "" {
			return true
		}
	}
	return false
}

func summarySeparator(lines []string) int {
	if len(lines) > 0 {
		return 1
	}
	return 0
}

func truncateEvidenceField(line string, budget int) string {
	return truncateEvidenceFieldWithOmitted(line, "", budget, 0)
}

func truncateEvidenceFieldWithOmitted(line, label string, budget, extraOmitted int) string {
	runes := []rune(line)
	for end := min(budget, len(runes)); end > 0; end-- {
		if !unicode.IsSpace(runes[end-1]) || insideEvidenceCodeSpan(runes[:end]) {
			continue
		}
		kept := strings.TrimRightFunc(string(runes[:end]), unicode.IsSpace)
		if len(kept) < len(label) || kept == "" {
			continue
		}
		omitted := len(runes) - len([]rune(kept)) + extraOmitted
		if kept == label {
			omitted--
		}
		result := kept + evidenceCharacterOmission(omitted)
		if len([]rune(result)) <= budget {
			return result
		}
	}
	omitted := len(runes) + extraOmitted
	if label != "" {
		omitted -= len([]rune(label)) + 1
	}
	result := label + evidenceCharacterOmission(omitted)
	if len([]rune(result)) <= budget {
		return result
	}
	return ""
}

func evidenceCharacterOmission(omitted int) string {
	return " [" + strconv.Itoa(omitted) + " characters omitted]"
}

func insideEvidenceCodeSpan(runes []rune) bool {
	open := 0
	for index := 0; index < len(runes); {
		if runes[index] != '`' {
			index++
			continue
		}
		end := index
		for end < len(runes) && runes[end] == '`' {
			end++
		}
		if open == 0 {
			open = end - index
		} else if end-index == open {
			open = 0
		}
		index = end
	}
	return open != 0
}

func summarizeUnstructuredEvidence(contents string) string {
	var lines []string
	var fence evidenceFenceState
	for _, line := range strings.Split(contents, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence.consumeLine(line).hiddenFromSummary {
			continue
		}
		if !isUnstructuredEvidenceContentLine(trimmed) {
			continue
		}
		lines = append(lines, trimmed)
	}
	if len(lines) == 0 {
		return "evidence.md is empty."
	}
	return limitUnstructuredEvidence(lines)
}

func limitUnstructuredEvidence(lines []string) string {
	var kept []string
	used := 0
	for index, line := range lines {
		length := len([]rune(line))
		var fits bool
		kept, fits = appendWithinEvidenceBudget(kept, line, maxPublicationEvidenceSummaryRunes-used)
		if fits {
			used += summarySeparator(kept[:len(kept)-1]) + length
			continue
		}
		if len(kept) > 0 {
			kept = append(kept, omissionMarker(lineOmissionMarker, len(lines)-index))
			return strings.Join(kept, "\n")
		}
		kept = append(kept, truncateEvidenceField(line, maxPublicationEvidenceSummaryRunes))
		if index+1 < len(lines) {
			kept = append(kept, omissionMarker(lineOmissionMarker, len(lines)-index-1))
		}
		return strings.Join(kept, "\n")
	}
	return strings.Join(kept, "\n")
}

func isUnstructuredEvidenceContentLine(trimmed string) bool {
	return trimmed != "" && !strings.HasPrefix(trimmed, "#")
}

const maxPublicationEvidenceSummaryRunes = 6000
