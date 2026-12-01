package splitter

import (
	"context"
	"kbchat/backend/internal/document/limits"
	"strings"
	"unicode"
	"unicode/utf8"

	"kbchat/backend/internal/document/parser"
)

const (
	DefaultChunkSize    = 800
	DefaultChunkOverlap = 120
)

type Chunk struct {
	Index      int
	Content    string
	TokenCount int
	PageNumber *int
	Metadata   map[string]any
}

type Splitter struct {
	chunkSize    int
	chunkOverlap int
}

type block struct {
	content       string
	fileType      string
	pageNumber    *int
	headingPath   []string
	headingOnly   bool
	structureType string
	startOffset   int
	endOffset     int
}

type textSpan struct {
	start int
	end   int
}

type tableCellPart struct {
	span    textSpan
	content string
}

type inlineCodeSpan struct {
	full textSpan
	body textSpan
}

type chunkBuilder struct {
	fileType       string
	pageNumber     *int
	headingPath    []string
	headingOnly    bool
	parts          []string
	structureTypes map[string]struct{}
	startOffset    int
	endOffset      int
}

func New(chunkSize int, chunkOverlap int) *Splitter {
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}
	if chunkOverlap < 0 || chunkOverlap >= chunkSize {
		chunkOverlap = DefaultChunkOverlap
	}
	return &Splitter{chunkSize: chunkSize, chunkOverlap: chunkOverlap}
}

func (s *Splitter) Split(text string) []Chunk {
	return s.SplitDocument(parser.ParsedDocument{
		FileType: "md",
		Segments: []parser.Segment{{Content: text}},
	})
}

func (s *Splitter) SplitDocument(document parser.ParsedDocument) []Chunk {
	chunks, _ := s.splitDocument(context.Background(), document, 0)
	return chunks
}

// SplitDocumentWithLimits aborts without exposing partial chunks. Nonpositive or
// excessive limits use the shared maximum; callers may supply a smaller budget.
func (s *Splitter) SplitDocumentWithLimits(ctx context.Context, document parser.ParsedDocument, maxChunks int) ([]Chunk, error) {
	if maxChunks <= 0 || maxChunks > limits.MaxChunks {
		maxChunks = limits.MaxChunks
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := parser.CheckTextLimit(document); err != nil {
		return nil, err
	}
	return s.splitDocument(ctx, document, maxChunks)
}

func (s *Splitter) splitDocument(ctx context.Context, document parser.ParsedDocument, maxChunks int) ([]Chunk, error) {
	fileType := normalizeFileType(document.FileType)
	chunks := make([]Chunk, 0)
	for _, segment := range document.Segments {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		emit := func(chunk Chunk) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if maxChunks > 0 && len(chunks) >= maxChunks {
				return limits.ErrExceeded
			}
			if segment.TextSource == "ocr" || segment.TextSource == "ocr_corrected" {
				chunk.Metadata["textSource"] = segment.TextSource
			}
			chunk.Index = len(chunks)
			chunks = append(chunks, chunk)
			return nil
		}
		if segment.Table != nil {
			if err := s.splitTableRowInto(ctx, fileType, segment.Table, maxChunks, emit); err != nil {
				return nil, err
			}
			continue
		}
		text := normalize(segment.Content)
		if text == "" {
			continue
		}
		current := chunkBuilder{}
		consume := func(original block) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			for item := range s.oversize(splitStream{ctx: ctx}, original) {
				if err := ctx.Err(); err != nil {
					return err
				}
				if current.empty() {
					current = s.newChunkBuilder(item, "")
					continue
				}
				if sameSource(current, item) && sameHeadingPath(current.headingPath, item.headingPath) && s.fits(current.withBlock(item)) {
					current.addBlock(item)
					continue
				}
				if err := emit(current.chunk(0, s.chunkSize)); err != nil {
					return err
				}
				overlap := ""
				if current.structureType() == "paragraph" && sameSource(current, item) && sameHeadingPath(current.headingPath, item.headingPath) {
					overlap = s.overlapText(current.body())
				}
				current = s.newChunkBuilder(item, overlap)
			}
			return ctx.Err()
		}
		if err := parseBlocksInto(ctx, text, structuredMarkdown(fileType), fileType, segment.PageNumber, consume); err != nil {
			return nil, err
		}
		if !current.empty() {
			if err := emit(current.chunk(0, s.chunkSize)); err != nil {
				return nil, err
			}
		}
	}
	return chunks, nil
}

func (s *Splitter) newChunkBuilder(item block, overlap string) chunkBuilder {
	if item.structureType != "paragraph" {
		overlap = ""
	}
	builder := newChunkBuilder(item, overlap)
	if overlap != "" && !s.fits(builder) {
		return newChunkBuilder(item, "")
	}
	return builder
}

func (s *Splitter) fits(builder chunkBuilder) bool {
	if builder.empty() {
		return true
	}
	return estimateTokens(builder.content()) <= s.chunkSize
}

func (s *Splitter) overlapText(content string) string {
	content = strings.TrimSpace(content)
	if content == "" || s.chunkOverlap <= 0 {
		return ""
	}
	return tailByTokenBudget(content, s.effectiveOverlapBudget())
}

func (s *Splitter) effectiveOverlapBudget() int {
	if s.chunkOverlap <= 0 {
		return 0
	}
	maxOverlap := s.chunkSize / 4
	if maxOverlap <= 0 {
		return 0
	}
	if s.chunkOverlap > maxOverlap {
		return maxOverlap
	}
	return s.chunkOverlap
}

func newChunkBuilder(item block, overlap string) chunkBuilder {
	builder := chunkBuilder{
		fileType:       item.fileType,
		pageNumber:     copyIntPointer(item.pageNumber),
		headingPath:    copyStrings(item.headingPath),
		headingOnly:    item.headingOnly,
		structureTypes: map[string]struct{}{},
		startOffset:    item.startOffset,
		endOffset:      item.endOffset,
	}
	if strings.TrimSpace(overlap) != "" {
		builder.parts = append(builder.parts, strings.TrimSpace(overlap))
	}
	builder.addBlock(item)
	return builder
}

func (b chunkBuilder) empty() bool {
	return len(b.parts) == 0
}

func (b chunkBuilder) body() string {
	body := strings.Join(b.parts, "\n\n")
	if len(b.parts) > 0 && startsWithWhitespace(b.parts[0]) {
		return strings.TrimRightFunc(body, unicode.IsSpace)
	}
	return strings.TrimSpace(body)
}

func (b chunkBuilder) content() string {
	body := b.body()
	if b.headingOnly {
		return body
	}
	prefix := headingPrefix(b.headingPath)
	if prefix == "" {
		return body
	}
	if body == "" {
		return prefix
	}
	return prefix + "\n" + body
}

func (b chunkBuilder) withBlock(item block) chunkBuilder {
	next := b
	next.parts = append(copyStrings(b.parts), item.content)
	next.structureTypes = copyStructureTypes(b.structureTypes)
	next.structureTypes[item.structureType] = struct{}{}
	if item.endOffset > next.endOffset {
		next.endOffset = item.endOffset
	}
	return next
}

func (b *chunkBuilder) addBlock(item block) {
	if b.structureTypes == nil {
		b.structureTypes = map[string]struct{}{}
	}
	b.parts = append(b.parts, item.content)
	b.headingOnly = b.headingOnly || item.headingOnly
	b.structureTypes[item.structureType] = struct{}{}
	if item.startOffset < b.startOffset {
		b.startOffset = item.startOffset
	}
	if item.endOffset > b.endOffset {
		b.endOffset = item.endOffset
	}
}

func (b chunkBuilder) chunk(index int, maxTokens int) Chunk {
	prefix := headingPrefix(b.headingPath)
	if b.headingOnly {
		prefix = ""
	}
	content := contentWithinBudget(prefix, b.body(), maxTokens)
	metadata := map[string]any{
		"fileType":      b.fileType,
		"headingPath":   copyStrings(b.headingPath),
		"structureType": b.structureType(),
		"startOffset":   b.startOffset,
		"endOffset":     b.endOffset,
	}
	if b.pageNumber != nil {
		metadata["pageNumber"] = *b.pageNumber
	}
	return Chunk{
		Index:      index,
		Content:    content,
		TokenCount: estimateTokens(content),
		PageNumber: copyIntPointer(b.pageNumber),
		Metadata:   metadata,
	}
}

func (b chunkBuilder) structureType() string {
	if len(b.structureTypes) == 1 {
		for value := range b.structureTypes {
			return value
		}
	}
	return "mixed"
}

// structuredMarkdown reports whether a file type is split with Markdown
// structure awareness. DOCX is included because the parser renders OOXML
// headings, lists and tables as Markdown so both formats share one chunk shape.
func structuredMarkdown(fileType string) bool {
	return fileType == "md" || fileType == "docx"
}

func parseBlocksInto(ctx context.Context, text string, markdown bool, fileType string, pageNumber *int, emit func(block) error) error {
	var emitErr error
	appendBlock := func(item block) {
		if emitErr == nil {
			emitErr = emit(item)
		}
	}
	lines := strings.SplitAfter(text, "\n")
	tableLines := map[int]struct{}{}
	if markdown {
		tableLines = markdownTableLineIndexes(ctx, lines)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	headingPath := []string{}
	pendingLines := 0
	pendingType := ""
	pendingStart := 0
	pendingEnd := 0
	offset := 0
	lastHeadingLevel := 0
	lastHeadingStart := 0
	lastHeadingEnd := 0
	contentAfterHeading := true

	appendPendingHeading := func() {
		if lastHeadingLevel == 0 || contentAfterHeading {
			return
		}
		appendBlock(block{
			content:       headingPrefix(headingPath),
			fileType:      fileType,
			pageNumber:    copyIntPointer(pageNumber),
			headingPath:   copyStrings(headingPath),
			headingOnly:   true,
			structureType: "heading",
			startOffset:   lastHeadingStart,
			endOffset:     lastHeadingEnd,
		})
		contentAfterHeading = true
	}

	flush := func() {
		if pendingLines == 0 {
			return
		}

		content := strings.TrimRightFunc(text[pendingStart:pendingEnd], unicode.IsSpace)
		contentSpan := textSpan{start: pendingStart, end: pendingStart + len(content)}
		if content != "" {
			appendBlock(block{
				content:       content,
				fileType:      fileType,
				pageNumber:    copyIntPointer(pageNumber),
				headingPath:   copyStrings(headingPath),
				structureType: pendingType,
				startOffset:   contentSpan.start,
				endOffset:     contentSpan.end,
			})
			contentAfterHeading = true
		}
		pendingLines = 0
		pendingType = ""
		pendingStart = 0
		pendingEnd = 0
	}

	for i := 0; i < len(lines); i++ {
		if emitErr != nil {
			return emitErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		raw := strings.TrimSuffix(lines[i], "\n")
		lineStart := offset
		lineEnd := offset + len(raw)
		offset += len(lines[i])
		trimmed := strings.TrimSpace(raw)

		if trimmed == "" {
			flush()
			continue
		}

		if markdown {
			structuralLine, structural := markdownBlockLine(raw)
			if level, title, ok := parseHeading(structuralLine); structural && ok {
				flush()
				if level <= lastHeadingLevel {
					appendPendingHeading()
				}
				headingPath = updateHeadingPath(headingPath, level, title)
				lastHeadingLevel = level
				titleSpan := headingTitleTextSpan(raw, level, title)
				lastHeadingStart = lineStart + titleSpan.start
				lastHeadingEnd = lineStart + titleSpan.end
				contentAfterHeading = false
				continue
			}
		}

		if markdown {
			if fence, ok := parseFence(raw); ok {
				flush()
				codeStart := lineStart
				codeEnd := lineEnd
				for i+1 < len(lines) {
					if err := ctx.Err(); err != nil {
						return err
					}
					i++
					raw = strings.TrimSuffix(lines[i], "\n")
					codeEnd = offset + len(raw)
					offset += len(lines[i])
					if isClosingFence(raw, fence) {
						break
					}
				}
				content, contentSpan := trimTextSpan(text, codeStart, codeEnd)
				if content != "" {
					_, _, bodyContent, _, paired := fencedCodeParts(content)
					if paired && strings.TrimSpace(bodyContent) == "" {
						continue
					}
					appendBlock(block{
						content:       content,
						fileType:      fileType,
						pageNumber:    copyIntPointer(pageNumber),
						headingPath:   copyStrings(headingPath),
						structureType: "code",
						startOffset:   contentSpan.start,
						endOffset:     contentSpan.end,
					})
					contentAfterHeading = true
				}
				continue
			}
		}

		lineType := "paragraph"
		if markdown {
			if _, ok := tableLines[i]; ok {
				lineType = "table"
			} else if pendingType == "list" && isIndentedListContinuation(raw) {
				lineType = "list"
			} else if structuralLine, ok := markdownBlockLine(raw); ok {
				lineType = structureTypeForLine(structuralLine)
			} else if pendingType == "list" && isListLine(trimmed) {
				lineType = "list"
			}
		}
		if pendingType != "" && pendingType != lineType {
			flush()
		}
		if pendingLines == 0 {
			pendingStart = lineStart
		}
		pendingLines++
		pendingType = lineType
		pendingEnd = lineEnd
	}

	flush()
	appendPendingHeading()
	return emitErr
}

func parseHeading(line string) (int, string, bool) {
	if !strings.HasPrefix(line, "#") {
		return 0, "", false
	}
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || level >= len(line) || !unicode.IsSpace(rune(line[level])) {
		return 0, "", false
	}
	titleText := strings.TrimRightFunc(line[level:], unicode.IsSpace)
	closingStart := len(titleText)
	for closingStart > 0 && titleText[closingStart-1] == '#' {
		closingStart--
	}
	if closingStart < len(titleText) && closingStart > 0 {
		preceding, _ := utf8.DecodeLastRuneInString(titleText[:closingStart])
		if unicode.IsSpace(preceding) {
			titleText = titleText[:closingStart]
		}
	}
	title := strings.TrimSpace(titleText)
	if title == "" {
		return 0, "", false
	}
	return level, title, true
}

func headingTitleTextSpan(line string, level int, title string) textSpan {
	markerStart := len(line) - len(strings.TrimLeftFunc(line, unicode.IsSpace))
	searchStart := markerStart + level
	relativeStart := strings.Index(line[searchStart:], title)
	if relativeStart < 0 {
		return textSpan{start: markerStart, end: len(line)}
	}
	start := searchStart + relativeStart
	return textSpan{start: start, end: start + len(title)}
}

func updateHeadingPath(path []string, level int, title string) []string {
	next := copyStrings(path)
	if len(next) >= level {
		next = next[:level-1]
	}
	for len(next) < level-1 {
		next = append(next, "")
	}
	return append(next, title)
}

func parseFence(line string) (string, bool) {
	line, ok := markdownBlockLine(line)
	if !ok || line == "" || (line[0] != '`' && line[0] != '~') {
		return "", false
	}
	length := 0
	for length < len(line) && line[length] == line[0] {
		length++
	}
	if length < 3 {
		return "", false
	}
	if line[0] == '`' && strings.ContainsRune(line[length:], '`') {
		return "", false
	}
	return line[:length], true
}

func isClosingFence(line string, fence string) bool {
	line, ok := markdownBlockLine(line)
	if !ok || len(line) < len(fence) || fence == "" {
		return false
	}
	length := 0
	for length < len(line) && line[length] == fence[0] {
		length++
	}
	return length >= len(fence) && strings.Trim(line[length:], " \t") == ""
}

func markdownBlockLine(line string) (string, bool) {
	indent := 0
	for indent < len(line) && line[indent] == ' ' {
		indent++
		if indent > 3 {
			return "", false
		}
	}
	if indent < len(line) && line[indent] == '\t' {
		return "", false
	}
	return line[indent:], true
}

func structureTypeForLine(line string) string {
	if isListLine(line) {
		return "list"
	}
	return "paragraph"
}

func markdownTableLineIndexes(ctx context.Context, lines []string) map[int]struct{} {
	result := make(map[int]struct{})
	for index := 0; index+1 < len(lines); index++ {
		if ctx.Err() != nil {
			return result
		}
		header, headerOK := markdownBlockLine(strings.TrimSuffix(lines[index], "\n"))
		separator, separatorOK := markdownBlockLine(strings.TrimSuffix(lines[index+1], "\n"))
		if !headerOK || !separatorOK {
			continue
		}
		header = strings.TrimSpace(header)
		separator = strings.TrimSpace(separator)
		headerColumns := markdownTableColumnCount(header)
		if headerColumns < 2 || headerColumns != markdownTableColumnCount(separator) || !isMarkdownTableSeparator(separator) {
			continue
		}

		result[index] = struct{}{}
		result[index+1] = struct{}{}
		next := index + 2
		for ; next < len(lines); next++ {
			if ctx.Err() != nil {
				return result
			}
			row, ok := markdownBlockLine(strings.TrimSuffix(lines[next], "\n"))
			if !ok {
				break
			}
			row = strings.TrimSpace(row)
			if row == "" || len(markdownTableDelimiterIndexes(row, 0, len(row))) == 0 {
				break
			}
			result[next] = struct{}{}
		}
		index = next - 1
	}
	return result
}

func markdownTableColumnCount(line string) int {
	line = strings.TrimSpace(line)
	pipes := markdownTableDelimiterIndexes(line, 0, len(line))
	if len(pipes) == 0 {
		return 1
	}
	columns := len(pipes) + 1
	if pipes[0] == 0 {
		columns--
	}
	if pipes[len(pipes)-1] == len(line)-1 {
		columns--
	}
	return columns
}

func isListLine(line string) bool {
	if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") || strings.HasPrefix(line, "+ ") {
		return true
	}
	_, ok := orderedListMarker(line)
	return ok
}

func isIndentedListContinuation(line string) bool {
	_, ok := listContinuationIndent(line)
	return ok
}

func listContinuationIndent(line string) (string, bool) {
	indent := 0
	end := 0
	for end < len(line) {
		switch line[end] {
		case ' ':
			indent++
		case '\t':
			indent += 4
		default:
			return line[:end], indent >= 2
		}
		end++
	}
	return "", false
}

func listMarker(line string) (string, bool) {
	contentStart := 0
	for contentStart < len(line) && (line[contentStart] == ' ' || line[contentStart] == '\t') {
		contentStart++
	}
	content := line[contentStart:]
	if strings.HasPrefix(content, "- ") || strings.HasPrefix(content, "* ") || strings.HasPrefix(content, "+ ") {
		return line[:contentStart+2], true
	}
	marker, ok := orderedListMarker(content)
	if !ok {
		return "", false
	}
	return line[:contentStart+len(marker)], true
}

func orderedListMarker(line string) (string, bool) {
	for markerEnd := 1; markerEnd+1 < len(line); markerEnd++ {
		if (line[markerEnd] != '.' && line[markerEnd] != ')') || line[markerEnd+1] != ' ' {
			continue
		}
		for _, r := range line[:markerEnd] {
			if !unicode.IsDigit(r) {
				return "", false
			}
		}
		return line[:markerEnd+2], true
	}
	return "", false
}

func fencedCodeParts(content string) (string, string, string, textSpan, bool) {
	firstEnd := strings.IndexByte(content, '\n')
	if firstEnd < 0 {
		return "", "", "", textSpan{}, false
	}
	lastStart := strings.LastIndexByte(content, '\n') + 1
	opening := strings.TrimSpace(content[:firstEnd])
	closing := strings.TrimSpace(content[lastStart:])
	fence, ok := parseFence(opening)
	if !ok || !isClosingFence(closing, fence) {
		return "", "", "", textSpan{}, false
	}
	bodyStart := firstEnd + 1
	bodyEnd := max(bodyStart, lastStart-1)
	span := textSpan{start: bodyStart, end: bodyEnd}
	return opening, closing, content[span.start:span.end], span, true
}

func tableCellTextSpans(text string, row textSpan) []textSpan {
	pipes := markdownTableDelimiterIndexes(text, row.start, row.end)
	if len(pipes) == 0 {
		return nil
	}

	cellStart := row.start
	pipeStart := 0
	if pipes[0] == row.start {
		cellStart = row.start + 1
		pipeStart = 1
	}
	cells := make([]textSpan, 0, len(pipes)+1)
	for _, pipe := range pipes[pipeStart:] {
		_, cell := trimTextSpan(text, cellStart, pipe)
		cells = append(cells, cell)
		cellStart = pipe + 1
	}
	if cellStart < row.end {
		_, cell := trimTextSpan(text, cellStart, row.end)
		cells = append(cells, cell)
	}
	return cells
}

func isEscapedMarkdownDelimiter(text string, index int) bool {
	backslashes := 0
	for previous := index - 1; previous >= 0 && text[previous] == '\\'; previous-- {
		backslashes++
	}
	return backslashes%2 == 1
}

func markdownTableDelimiterIndexes(text string, start, end int) []int {
	delimiters := make([]int, 0)
	for index := start; index < end; {
		if text[index] == '`' && !isEscapedMarkdownDelimiter(text, index) {
			runEnd := index + 1
			for runEnd < end && text[runEnd] == '`' {
				runEnd++
			}
			if closing := findClosingBacktickRun(text, runEnd, end, runEnd-index); closing >= 0 {
				index = closing + (runEnd - index)
				continue
			}
			index = runEnd
			continue
		}
		if text[index] == '|' && !isEscapedMarkdownDelimiter(text, index) {
			delimiters = append(delimiters, index)
		}
		_, size := utf8.DecodeRuneInString(text[index:end])
		index += size
	}
	return delimiters
}

func findClosingBacktickRun(text string, start, end, openingLength int) int {
	for index := start; index < end; {
		if text[index] != '`' {
			_, size := utf8.DecodeRuneInString(text[index:end])
			index += size
			continue
		}
		runEnd := index + 1
		for runEnd < end && text[runEnd] == '`' {
			runEnd++
		}
		if runEnd-index == openingLength {
			return index
		}
		index = runEnd
	}
	return -1
}

func formatMarkdownTableRow(cells []string) string {
	return "| " + strings.Join(cells, " | ") + " |"
}

func isMarkdownTableSeparator(line string) bool {
	line = strings.Trim(strings.TrimSpace(line), "|")
	cells := strings.Split(line, "|")
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		cell = strings.Trim(strings.TrimSpace(cell), ":")
		if len(cell) < 3 || strings.Trim(cell, "-") != "" {
			return false
		}
	}
	return true
}

func protectInlineCodeFragment(fragment string) string {
	maxRun := 0
	for index := 0; index < len(fragment); {
		if fragment[index] != '`' {
			_, size := utf8.DecodeRuneInString(fragment[index:])
			index += size
			continue
		}
		runEnd := index + 1
		for runEnd < len(fragment) && fragment[runEnd] == '`' {
			runEnd++
		}
		if runEnd-index > maxRun {
			maxRun = runEnd - index
		}
		index = runEnd
	}
	fence := strings.Repeat("`", maxRun+1)
	return fence + fragment + fence
}

func trimTextSpan(text string, start int, end int) (string, textSpan) {
	if start < 0 {
		start = 0
	}
	if end > len(text) {
		end = len(text)
	}
	if start >= end {
		return "", textSpan{start: start, end: start}
	}
	raw := text[start:end]
	content := strings.TrimSpace(raw)
	if content == "" {
		return "", textSpan{start: start, end: start}
	}
	relativeStart := strings.Index(raw, content)
	span := textSpan{
		start: start + relativeStart,
		end:   start + relativeStart + len(content),
	}
	return content, span
}

func tailByTokenBudget(text string, budget int) string {
	text = strings.TrimSpace(text)
	if text == "" || budget <= 0 {
		return ""
	}
	start := len(text)
	for start > 0 {
		_, size := utf8.DecodeLastRuneInString(text[:start])
		candidateStart := start - size
		if estimateTokens(strings.TrimSpace(text[candidateStart:])) > budget {
			break
		}
		start = candidateStart
	}
	return strings.TrimSpace(text[start:])
}

func contentWithinBudget(prefix string, body string, budget int) string {
	prefix = strings.TrimSpace(prefix)
	leadingWhitespace := body[:len(body)-len(strings.TrimLeftFunc(body, unicode.IsSpace))]
	body = strings.TrimRightFunc(body, unicode.IsSpace)
	if leadingWhitespace == "" {
		body = strings.TrimLeftFunc(body, unicode.IsSpace)
	}
	content := body
	if prefix != "" && body != "" {
		content = prefix + "\n" + body
	} else if prefix != "" {
		content = prefix
	}
	if estimateTokens(content) <= budget {
		return content
	}

	if estimateTokens(body) > budget {
		body = leadingWhitespace + trimContentToBudget(strings.TrimSpace(body), budget)
	}
	remaining := budget - estimateTokens(body)
	if remaining <= 0 || prefix == "" {
		return body
	}
	prefix = trimContentToBudget(prefix, remaining)
	if prefix == "" {
		return body
	}
	if body == "" {
		return prefix
	}
	return prefix + "\n" + body
}

func startsWithWhitespace(text string) bool {
	if text == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(text)
	return unicode.IsSpace(r)
}

func trimContentToBudget(text string, budget int) string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return ""
	}
	var kept []string
	for _, word := range words {
		next := append(copyStrings(kept), word)
		if estimateTokens(strings.Join(next, " ")) > budget {
			break
		}
		kept = next
	}
	return strings.Join(kept, " ")
}

func headingPrefix(path []string) string {
	cleaned := make([]string, 0, len(path))
	for _, item := range path {
		item = strings.TrimSpace(item)
		if item != "" {
			cleaned = append(cleaned, item)
		}
	}
	return strings.Join(cleaned, " > ")
}

func normalize(text string) string {
	text = strings.TrimPrefix(text, "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return text
}

func estimateTokens(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}

	count := 0
	for field := range strings.FieldsSeq(text) {
		count += estimateFieldTokens(field)
	}
	return count
}

func estimateFieldTokens(text string) int {
	const asciiRunesPerToken = 4

	tokens := 0
	asciiRunes := 0
	flushASCII := func() {
		if asciiRunes == 0 {
			return
		}
		tokens += (asciiRunes + asciiRunesPerToken - 1) / asciiRunesPerToken
		asciiRunes = 0
	}

	for _, r := range text {
		if r <= unicode.MaxASCII {
			asciiRunes++
			continue
		}
		flushASCII()
		tokens++
	}
	flushASCII()
	return tokens
}

func normalizeFileType(fileType string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(fileType)), ".")
}

func sameSource(builder chunkBuilder, item block) bool {
	if normalizeFileType(builder.fileType) != normalizeFileType(item.fileType) {
		return false
	}
	if builder.pageNumber == nil || item.pageNumber == nil {
		return builder.pageNumber == nil && item.pageNumber == nil
	}
	return *builder.pageNumber == *item.pageNumber
}

func sameHeadingPath(left []string, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func copyIntPointer(value *int) *int {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func copyStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	copied := make([]string, len(values))
	copy(copied, values)
	return copied
}

func copyStructureTypes(values map[string]struct{}) map[string]struct{} {
	copied := make(map[string]struct{}, len(values))
	for key, value := range values {
		copied[key] = value
	}
	return copied
}
