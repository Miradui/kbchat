package splitter

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"kbchat/backend/internal/document/limits"
	"kbchat/backend/internal/document/parser"
)

func TestChunkResourceLimitBoundary(t *testing.T) {
	for _, count := range []int{limits.MaxChunks, limits.MaxChunks + 1} {
		segments := make([]parser.Segment, count)
		for i := range segments {
			segments[i].Content = "one"
		}
		doc := parser.ParsedDocument{FileType: "txt", Segments: segments}
		for _, cap := range []int{0, limits.MaxChunks, limits.MaxChunks + 1} {
			chunks, err := New(800, 120).SplitDocumentWithLimits(context.Background(), doc, cap)
			if count > limits.MaxChunks {
				if !errors.Is(err, limits.ErrExceeded) || chunks != nil {
					t.Fatalf("count=%d cap=%d chunks=%d err=%v", count, cap, len(chunks), err)
				}
			} else if err != nil || len(chunks) != count {
				t.Fatalf("boundary rejected: %d %v", len(chunks), err)
			}
		}
	}
}

func TestChunkLimitsPreserveStructureAndOffsets(t *testing.T) {
	for _, text := range []string{"# A\n\nparagraph one.\n\n## B\n\n- first\n- second", "| name | value |\n| --- | --- |\n| a | `one` `two` " + strings.Repeat("中文", 100) + " |", "```go\n  one\n\n  two\n```", strings.Repeat("a\n\n", 50)} {
		doc := parser.ParsedDocument{FileType: "md", Segments: []parser.Segment{{Content: text}}}
		s := New(30, 5)
		want := s.SplitDocument(doc)
		got, err := s.SplitDocumentWithLimits(context.Background(), doc, len(want))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("compatibility failed: %v", err)
		}
	}
}

func TestChunkLimitsDenseHeadingsAndLargeBlocks(t *testing.T) {
	var headings strings.Builder
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&headings, "# heading %d\n", i)
	}
	fixtures := []parser.ParsedDocument{
		{FileType: "md", Segments: []parser.Segment{{Content: headings.String()}}},
		{FileType: "txt", Segments: []parser.Segment{{Content: strings.Repeat("a", 1<<20)}}},
		{FileType: "csv", Segments: []parser.Segment{{Table: &parser.TableRow{Headers: []string{"value"}, Values: []string{strings.Repeat("中", 30000)}}}}},
	}
	for _, doc := range fixtures {
		chunks, err := New(30, 5).SplitDocumentWithLimits(context.Background(), doc, 2)
		if chunks != nil || !errors.Is(err, limits.ErrExceeded) {
			t.Fatalf("expected no partial chunks: %d %v", len(chunks), err)
		}
	}
	// Many blocks may merge: the budget is on emitted chunks, not source blocks.
	doc := parser.ParsedDocument{FileType: "txt", Segments: []parser.Segment{{Content: strings.Repeat("a\n\n", 100)}}}
	chunks, err := New(800, 0).SplitDocumentWithLimits(context.Background(), doc, 1)
	if err != nil || len(chunks) != 1 {
		t.Fatalf("legal block merge rejected: %d %v", len(chunks), err)
	}
}

func TestChunkLimitsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	chunks, err := New(800, 120).SplitDocumentWithLimits(ctx, parser.ParsedDocument{}, 1)
	if chunks != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}
