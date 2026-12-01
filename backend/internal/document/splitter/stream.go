package splitter

import (
	"context"
	"iter"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A stream keeps only the current span and one lookahead. Returning false from
// yield stops every nested generator, including within a single oversized cell.
type splitStream struct{ ctx context.Context }

func (g splitStream) active() bool { return g.ctx.Err() == nil }

func (g splitStream) units(text, kind string) iter.Seq[textSpan] {
	return func(yield func(textSpan) bool) {
		send := func(start, end int) bool {
			_, span := trimTextSpan(text, start, end)
			return span.end == span.start || (g.active() && yield(span))
		}
		switch kind {
		case "paragraph":
			for start := 0; start < len(text) && g.active(); {
				sep := strings.Index(text[start:], "\n\n")
				end := len(text)
				if sep >= 0 {
					end = start + sep
				}
				if !send(start, end) {
					return
				}
				if sep < 0 {
					return
				}
				start = end + 2
				for start < len(text) && text[start] == '\n' {
					start++
				}
			}
		case "line", "list":
			for start := 0; start < len(text) && g.active(); {
				end := len(text)
				if pos := strings.IndexByte(text[start:], '\n'); pos >= 0 {
					end = start + pos
				}
				if kind == "list" {
					raw := strings.TrimRightFunc(text[start:end], unicode.IsSpace)
					if strings.TrimSpace(raw) != "" && !yield(textSpan{start, start + len(raw)}) {
						return
					}
				} else if !send(start, end) {
					return
				}
				start = end + 1
			}
		case "sentence":
			start := 0
			for index, r := range text {
				if !g.active() {
					return
				}
				if strings.ContainsRune(".!?。！？；;", r) {
					end := index + utf8.RuneLen(r)
					if !send(start, end) {
						return
					}
					start = end
				}
			}
			send(start, len(text))
		case "word":
			start := -1
			for index, r := range text {
				if !g.active() {
					return
				}
				if unicode.IsSpace(r) {
					if start >= 0 && !yield(textSpan{start, index}) {
						return
					}
					start = -1
				} else if start < 0 {
					start = index
				}
			}
			if start >= 0 && g.active() {
				yield(textSpan{start, len(text)})
			}
		default:
			for index := 0; index < len(text) && g.active(); {
				_, size := utf8.DecodeRuneInString(text[index:])
				if kind == "cell" && text[index] == '\\' && index+1 < len(text) && text[index+1] == '|' && isEscapedMarkdownDelimiter(text, index+1) {
					size = 2
				}
				if !yield(textSpan{index, index + size}) {
					return
				}
				index += size
			}
		}
	}
}

func (g splitStream) text(text string, budget int) iter.Seq[textSpan] {
	return func(yield func(textSpan) bool) {
		if !g.active() {
			return
		}
		content, whole := trimTextSpan(text, 0, len(text))
		if content == "" {
			return
		}
		if estimateTokens(content) <= budget {
			yield(whole)
			return
		}
		for _, kind := range []string{"paragraph", "sentence", "word"} {
			count := 0
			for range g.units(text, kind) {
				count++
				if count == 2 {
					break
				}
			}
			if !g.active() {
				return
			}
			if count > 1 {
				g.pack(text, g.units(text, kind), budget)(yield)
				return
			}
		}
		g.pack(text, g.units(text, "rune"), budget)(yield)
	}
}

func (g splitStream) pack(text string, units iter.Seq[textSpan], budget int) iter.Seq[textSpan] {
	return func(yield func(textSpan) bool) {
		var pending textSpan
		hasPending := false
		for raw := range units {
			if !g.active() {
				return
			}
			content, unit := trimTextSpan(text, raw.start, raw.end)
			if content == "" {
				continue
			}
			if hasPending {
				candidate, span := trimTextSpan(text, pending.start, unit.end)
				if estimateTokens(candidate) <= budget {
					pending = span
					continue
				}
				if !yield(pending) {
					return
				}
				hasPending = false
			}
			if estimateTokens(content) > budget {
				for nested := range g.text(content, budget) {
					if !yield(textSpan{unit.start + nested.start, unit.start + nested.end}) {
						return
					}
				}
			} else {
				pending = unit
				hasPending = true
			}
		}
		if hasPending && g.active() {
			yield(pending)
		}
	}
}

func (g splitStream) lineAware(text string, budget int) iter.Seq[textSpan] {
	count := 0
	for range g.units(text, "line") {
		count++
		if count == 2 {
			break
		}
	}
	if count > 1 {
		return g.pack(text, g.units(text, "line"), budget)
	}
	return g.text(text, budget)
}
func (g splitStream) blocks(item block, spans iter.Seq[textSpan], decorate func(string) string) iter.Seq[block] {
	return func(yield func(block) bool) {
		for span := range spans {
			if !g.active() {
				return
			}
			part := item.content[span.start:span.end]
			if part == "" {
				continue
			}
			if decorate != nil {
				part = decorate(part)
			}
			next := item
			next.content = part
			next.pageNumber = copyIntPointer(item.pageNumber)
			next.headingPath = copyStrings(item.headingPath)
			next.startOffset = item.startOffset + span.start
			next.endOffset = item.startOffset + span.end
			if !yield(next) {
				return
			}
		}
	}
}
func shifted(spans iter.Seq[textSpan], offset int) iter.Seq[textSpan] {
	return func(yield func(textSpan) bool) {
		for span := range spans {
			if !yield(textSpan{offset + span.start, offset + span.end}) {
				return
			}
		}
	}
}
func singleSpan(span textSpan) iter.Seq[textSpan] {
	return func(yield func(textSpan) bool) { yield(span) }
}

func (s *Splitter) oversize(g splitStream, item block) iter.Seq[block] {
	return func(yield func(block) bool) {
		if !g.active() {
			return
		}
		if s.fits(newChunkBuilder(item, "")) {
			yield(item)
			return
		}
		budget := max(1, s.chunkSize-estimateTokens(headingPrefix(item.headingPath)))
		if item.structureType == "paragraph" {
			if overlap := s.effectiveOverlapBudget(); overlap > 0 && budget > overlap {
				budget -= overlap
			}
		}
		switch item.structureType {
		case "code":
			g.code(item, budget)(yield)
		case "heading":
			if len(item.headingPath) > 0 {
				item.content = item.headingPath[len(item.headingPath)-1]
			}
			g.blocks(item, g.text(item.content, s.chunkSize), nil)(yield)
		case "table":
			g.table(item, budget)(yield)
		case "list":
			g.list(item, budget)(yield)
		default:
			g.blocks(item, g.text(item.content, budget), nil)(yield)
		}
	}
}

func (g splitStream) list(item block, budget int) iter.Seq[block] {
	return func(yield func(block) bool) {
		var pending textSpan
		hasPending := false
		flush := func() bool {
			if !hasPending {
				return true
			}
			hasPending = false
			for part := range g.blocks(item, singleSpan(pending), nil) {
				if !yield(part) {
					return false
				}
			}
			return g.active()
		}
		for line := range g.units(item.content, "list") {
			content := item.content[line.start:line.end]
			if estimateTokens(content) <= budget {
				if hasPending && estimateTokens(strings.TrimSpace(item.content[pending.start:line.end])) > budget {
					if !flush() {
						return
					}
				}
				if !hasPending {
					_, pending = trimTextSpan(item.content, line.start, line.end)
					hasPending = true
				} else {
					pending.end = line.end
				}
				continue
			}
			if !flush() {
				return
			}
			marker, ok := listMarker(content)
			if !ok {
				marker, ok = listContinuationIndent(content)
			}
			bodyContent, body := trimTextSpan(item.content, line.start+len(marker), line.end)
			bodyBudget := budget - estimateTokens(marker)
			if !ok || bodyContent == "" || bodyBudget < 1 {
				for part := range g.blocks(item, shifted(g.text(content, budget), line.start), nil) {
					if !yield(part) {
						return
					}
				}
				continue
			}
			first := true
			for part := range g.blocks(item, shifted(g.text(bodyContent, bodyBudget), body.start), func(part string) string { return marker + part }) {
				if first {
					part.startOffset = item.startOffset + line.start
					first = false
				}
				if !yield(part) {
					return
				}
			}
		}
		flush()
	}
}

func (g splitStream) codeBody(text string, budget int) iter.Seq[textSpan] {
	return func(yield func(textSpan) bool) {
		var pending textSpan
		hasPending := false
		start := 0
		for next := range g.lineAware(text, budget) {
			if hasPending {
				end := next.start
				if newline := strings.LastIndex(text[pending.end:next.start], "\n"); newline >= 0 {
					end = pending.end + newline + 1
				}
				if !yield(textSpan{start, end}) {
					return
				}
				start = end
			}
			pending = next
			hasPending = true
		}
		if hasPending && g.active() {
			yield(textSpan{start, len(text)})
		}
	}
}
func (g splitStream) code(item block, budget int) iter.Seq[block] {
	return func(yield func(block) bool) {
		opening, closing, body, span, ok := fencedCodeParts(item.content)
		if !ok {
			g.blocks(item, g.lineAware(item.content, budget), nil)(yield)
			return
		}
		if strings.TrimSpace(body) == "" {
			return
		}
		bodyBudget := budget - estimateTokens(opening+"\n"+closing)
		if bodyBudget < 1 {
			g.blocks(item, shifted(g.codeBody(body, budget), span.start), nil)(yield)
			return
		}
		g.blocks(item, shifted(g.codeBody(body, bodyBudget), span.start), func(content string) string {
			if strings.HasSuffix(content, "\n") {
				return opening + "\n" + content + closing
			}
			return opening + "\n" + content + "\n" + closing
		})(yield)
	}
}

func (g splitStream) table(item block, budget int) iter.Seq[block] {
	return func(yield func(block) bool) {
		firstLines := make([]textSpan, 0, 3)
		for line := range g.units(item.content, "line") {
			firstLines = append(firstLines, line)
			if len(firstLines) == 3 {
				break
			}
		}
		if len(firstLines) < 3 {
			g.blocks(item, g.lineAware(item.content, budget), nil)(yield)
			return
		}
		header := item.content[firstLines[0].start:firstLines[1].end]
		separator := item.content[firstLines[1].start:firstLines[1].end]
		bodyBudget := budget - estimateTokens(header)
		if !isMarkdownTableSeparator(separator) {
			g.blocks(item, g.lineAware(item.content, budget), nil)(yield)
			return
		}
		if bodyBudget < 1 {
			for line := range g.units(item.content, "line") {
				for part := range g.cellParts(item.content[line.start:line.end], budget) {
					span := textSpan{line.start + part.span.start, line.start + part.span.end}
					for b := range g.blocks(item, singleSpan(span), func(string) string { return part.content }) {
						if !yield(b) {
							return
						}
					}
				}
			}
			return
		}
		first := true
		emit := func(b block) bool {
			if first {
				b.startOffset = item.startOffset + firstLines[0].start
				first = false
			}
			return yield(b)
		}
		var pending textSpan
		hasPending := false
		flush := func() bool {
			if !hasPending {
				return true
			}
			hasPending = false
			for part := range g.blocks(item, singleSpan(pending), func(content string) string { return header + "\n" + content }) {
				if !emit(part) {
					return false
				}
			}
			return g.active()
		}
		index := 0
		for row := range g.units(item.content, "line") {
			index++
			if index <= 2 {
				continue
			}
			rowContent := item.content[row.start:row.end]
			if estimateTokens(rowContent) <= bodyBudget {
				if hasPending && estimateTokens(strings.TrimSpace(item.content[pending.start:row.end])) > bodyBudget {
					if !flush() {
						return
					}
				}
				if !hasPending {
					pending = row
					hasPending = true
				} else {
					pending.end = row.end
				}
				continue
			}
			if !flush() {
				return
			}
			cells := tableCellTextSpans(item.content, row)
			cellBudget := bodyBudget - estimateTokens(formatMarkdownTableRow(make([]string, len(cells))))
			if len(cells) == 0 || cellBudget < 1 {
				for part := range g.cellParts(rowContent, bodyBudget) {
					span := textSpan{row.start + part.span.start, row.start + part.span.end}
					for b := range g.blocks(item, singleSpan(span), func(string) string { return header + "\n" + part.content }) {
						if !emit(b) {
							return
						}
					}
				}
				continue
			}
			for cellIndex, cell := range cells {
				for part := range g.cellParts(item.content[cell.start:cell.end], cellBudget) {
					values := make([]string, len(cells))
					values[cellIndex] = part.content
					rowPart := formatMarkdownTableRow(values)
					span := textSpan{cell.start + part.span.start, cell.start + part.span.end}
					for b := range g.blocks(item, singleSpan(span), func(string) string { return header + "\n" + rowPart }) {
						if !emit(b) {
							return
						}
					}
				}
			}
		}
		flush()
	}
}

func (g splitStream) plainCell(text string, start, end, budget int) iter.Seq[tableCellPart] {
	return func(yield func(tableCellPart) bool) {
		if start >= end {
			return
		}
		content := text[start:end]
		spans := g.text(content, budget)
		// Only escaped pipes require the historical fallback scan; ordinary long
		// cells can emit their first part without visiting all later parts.
		if strings.Contains(content, "\\|") {
			first := true
			for span := range spans {
				if !first && span.start < len(content) && content[span.start] == '|' && isEscapedMarkdownDelimiter(content, span.start) {
					spans = g.pack(content, g.units(content, "cell"), budget)
					break
				}
				first = false
			}
		}
		for span := range spans {
			shifted := textSpan{start + span.start, start + span.end}
			if !yield(tableCellPart{shifted, text[shifted.start:shifted.end]}) {
				return
			}
		}
	}
}
func (g splitStream) inlineCode(text string, code inlineCodeSpan, budget int) iter.Seq[tableCellPart] {
	return func(yield func(tableCellPart) bool) {
		body := text[code.body.start:code.body.end]
		if body == "" {
			if g.active() {
				yield(tableCellPart{code.full, text[code.full.start:code.full.end]})
			}
			return
		}
		for start := 0; start < len(body) && g.active(); {
			chosenEnd := start
			chosenContent := ""
			for end := start; end < len(body) && g.active(); {
				_, size := utf8.DecodeRuneInString(body[end:])
				end += size
				decorated := protectInlineCodeFragment(body[start:end])
				if estimateTokens(decorated) > budget {
					break
				}
				chosenEnd = end
				chosenContent = decorated
			}
			if !g.active() {
				return
			}
			if chosenEnd == start {
				_, size := utf8.DecodeRuneInString(body[start:])
				chosenEnd = start + size
				chosenContent = body[start:chosenEnd]
			}
			span := textSpan{code.body.start + start, code.body.start + chosenEnd}
			if start == 0 {
				span.start = code.full.start
			}
			if chosenEnd == len(body) {
				span.end = code.full.end
			}
			if !yield(tableCellPart{span, chosenContent}) {
				return
			}
			start = chosenEnd
		}
	}
}
func (g splitStream) cellParts(text string, budget int) iter.Seq[tableCellPart] {
	return func(yield func(tableCellPart) bool) {
		cursor := 0
		for index := 0; index < len(text) && g.active(); {
			if text[index] != '`' || isEscapedMarkdownDelimiter(text, index) {
				_, size := utf8.DecodeRuneInString(text[index:])
				index += size
				continue
			}
			runEnd := index + 1
			for runEnd < len(text) && text[runEnd] == '`' {
				runEnd++
			}
			openingLength := runEnd - index
			closing := findClosingBacktickRun(text, runEnd, len(text), openingLength)
			if closing < 0 {
				index = runEnd
				continue
			}
			for part := range g.plainCell(text, cursor, index, budget) {
				if !yield(part) {
					return
				}
			}
			code := inlineCodeSpan{textSpan{index, closing + openingLength}, textSpan{runEnd, closing}}
			raw := text[code.full.start:code.full.end]
			if estimateTokens(raw) <= budget {
				if !yield(tableCellPart{code.full, raw}) {
					return
				}
			} else {
				for part := range g.inlineCode(text, code, budget) {
					if !yield(part) {
						return
					}
				}
			}
			index = code.full.end
			cursor = index
		}
		for part := range g.plainCell(text, cursor, len(text), budget) {
			if !yield(part) {
				return
			}
		}
	}
}
