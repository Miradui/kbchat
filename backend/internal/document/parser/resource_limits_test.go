package parser

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kbchat/backend/internal/document/limits"
)

func TestTextResourceLimitBoundary(t *testing.T) {
	for _, typ := range []string{"txt", "md"} {
		for _, size := range []int{limits.MaxTextBytes, limits.MaxTextBytes + 1} {
			content := []byte(strings.Repeat("a", size))
			path := filepath.Join(t.TempDir(), "text."+typ)
			if err := os.WriteFile(path, content, 0600); err != nil {
				t.Fatal(err)
			}
			for _, parse := range []func() (ParsedDocument, error){func() (ParsedDocument, error) { return NewDefaultParser().ParseDocument(path, typ) }, func() (ParsedDocument, error) { return NewDefaultParser().ParseBytes(content, typ) }} {
				doc, err := parse()
				if size > limits.MaxTextBytes {
					if !errors.Is(err, limits.ErrExceeded) || len(doc.Segments) > 0 {
						t.Fatalf("%s size %d: document=%d err=%v", typ, size, len(doc.Segments), err)
					}
				} else if err != nil || len(doc.Segments) != 1 || len(doc.Segments[0].Content) != size {
					t.Fatalf("boundary rejected: %v", err)
				}
			}
		}
	}
}

func TestTextResourceLimitCountsTableAndSegments(t *testing.T) {
	row := &TableRow{Headers: []string{"value"}, Values: []string{strings.Repeat("a", limits.MaxTextBytes)}}
	if err := CheckTextLimit(ParsedDocument{Segments: []Segment{{Table: row}}}); !errors.Is(err, limits.ErrExceeded) {
		t.Fatalf("table text bypassed: %v", err)
	}
	doc := ParsedDocument{Segments: []Segment{{Content: strings.Repeat("a", limits.MaxTextBytes/2)}, {Content: strings.Repeat("b", limits.MaxTextBytes/2)}}}
	if err := CheckTextLimit(doc); err != nil {
		t.Fatal(err)
	}
	doc.Segments = append(doc.Segments, Segment{Content: "x"})
	if err := CheckTextLimit(doc); !errors.Is(err, limits.ErrExceeded) {
		t.Fatalf("segment total bypassed: %v", err)
	}
}
