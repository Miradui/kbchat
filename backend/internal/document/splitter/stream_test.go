package splitter

import (
	"context"
	"errors"
	"iter"
	"runtime"
	"strings"
	"testing"

	"kbchat/backend/internal/document/limits"
	"kbchat/backend/internal/document/parser"
)

func TestStreamPackStopsConsumingSource(t *testing.T) {
	text := strings.Repeat("a", 100000)
	consumed := 0
	source := iter.Seq[textSpan](func(yield func(textSpan) bool) {
		for index := range len(text) {
			consumed++
			if !yield(textSpan{index, index + 1}) {
				return
			}
		}
	})
	produced := 0
	for span := range (splitStream{context.Background()}).pack(text, source, 1) {
		produced++
		if span != (textSpan{0, 4}) {
			t.Fatalf("unexpected first fragment: %+v", span)
		}
		break
	}
	if produced != 1 || consumed != 5 {
		t.Fatalf("producer read beyond the one-span lookahead: produced=%d consumed=%d", produced, consumed)
	}
}

func TestStreamOversizeStopsOnCancellation(t *testing.T) {
	fixtures := map[string]string{
		"paragraph": strings.Repeat("中文", 20000),
		"heading":   strings.Repeat("中文", 20000),
		"code":      "```go\n" + strings.Repeat("  call()\n", 10000) + "```",
		"list":      "- " + strings.Repeat("中文", 20000),
		"table":     "| A | B |\n| --- | --- |\n| " + strings.Repeat("中文", 20000) + " | x |",
	}
	for kind, text := range fixtures {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			item := block{content: text, structureType: kind, fileType: "md"}
			emitted := 0
			for range New(30, 0).oversize(splitStream{ctx}, item) {
				emitted++
				cancel()
			}
			if emitted != 1 {
				t.Fatalf("expected cancellation to stop immediately after first fragment, got %d", emitted)
			}
		})
	}
}

func TestStreamLongStructuredDocumentsEnforceLimit(t *testing.T) {
	for kind, text := range map[string]string{
		"code":  "```go\n" + strings.Repeat("  call()\n", 10000) + "```",
		"list":  "- " + strings.Repeat("中文", 20000),
		"table": "| A | B |\n| --- | --- |\n| `" + strings.Repeat("a|b", 20000) + "` | x |",
	} {
		t.Run(kind, func(t *testing.T) {
			doc := parser.ParsedDocument{FileType: "md", Segments: []parser.Segment{{Content: text}}}
			chunks, err := New(30, 0).SplitDocumentWithLimits(context.Background(), doc, 2)
			if chunks != nil || !errors.Is(err, limits.ErrExceeded) {
				t.Fatalf("partial result or missing limit: chunks=%d err=%v", len(chunks), err)
			}
		})
	}
}

func TestTableRowStopsAtFirstEmissionError(t *testing.T) {
	for _, cause := range []error{limits.ErrExceeded, context.Canceled} {
		emitted := 0
		row := &parser.TableRow{Headers: []string{"value"}, Values: []string{strings.Repeat("中文", 20000)}}
		err := New(30, 0).splitTableRowInto(context.Background(), "csv", row, 2, func(Chunk) error { emitted++; return cause })
		if !errors.Is(err, cause) || emitted != 1 {
			t.Fatalf("first error overwritten or ignored: calls=%d err=%v", emitted, err)
		}
	}
}

func TestTableRowCancellationDuringGeneration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	emitted := 0
	row := &parser.TableRow{Headers: []string{"value"}, Values: []string{strings.Repeat("中文", 20000)}}
	err := New(30, 0).splitTableRowInto(ctx, "csv", row, 2, func(Chunk) error { emitted++; cancel(); return nil })
	if !errors.Is(err, context.Canceled) || emitted != 1 {
		t.Fatalf("cancel after emission: calls=%d err=%v", emitted, err)
	}
}

// Supplement the deterministic source-consumption check with an allocation
// regression: stopping after one part must not allocate one object per rune.
func TestStreamFirstFragmentDoesNotAllocateAllParts(t *testing.T) {
	text := strings.Repeat("中", 300000)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	count := 0
	for range New(30, 0).oversize(splitStream{context.Background()}, block{content: text, structureType: "paragraph"}) {
		count++
		break
	}
	runtime.ReadMemStats(&after)
	if count != 1 {
		t.Fatal("missing first fragment")
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Fatalf("first fragment allocated %d bytes for a %d-byte input", allocated, len(text))
	}
}
