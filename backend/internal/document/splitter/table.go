package splitter

import (
	"context"
	"kbchat/backend/internal/document/parser"
	"strings"
)

// Keep each row's provenance and column label on every fragment. Rows and
// worksheets never share a chunk, including when a single cell needs splitting.
func (s *Splitter) splitTableRowInto(ctx context.Context, fileType string, row *parser.TableRow, maxChunks int, emit func(Chunk) error) error {
	prefix := row.Prefix() + "\n"
	var emitErr error
	parts := []string{}
	flush := func() error {
		if len(parts) == 0 {
			return nil
		}
		content := prefix + strings.Join(parts, "\n")
		emitErr = emit(Chunk{Content: content, TokenCount: estimateTokens(content), Metadata: map[string]any{
			"fileType": fileType, "structureType": "table_row", "table": map[string]any{"sheetName": row.SheetName, "rowStart": row.RowStart, "rowEnd": row.RowEnd, "headerRow": row.HeaderRow},
		}})
		parts = nil
		return emitErr
	}
	for i, value := range row.Values {
		if err := ctx.Err(); err != nil {
			return err
		}
		if emitErr != nil {
			return emitErr
		}
		if strings.TrimSpace(value) == "" {
			continue
		}
		label := row.Headers[i] + "："
		budget := max(8, s.chunkSize-estimateTokens(prefix+label)-2)
		for span := range (splitStream{ctx: ctx}).text(value, budget) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if emitErr != nil {
				return emitErr
			}
			part := label + value[span.start:span.end]
			if len(parts) > 0 && estimateTokens(prefix+strings.Join(parts, "\n")+"\n"+part) > s.chunkSize {
				if err := flush(); err != nil {
					return err
				}
			}
			parts = append(parts, part)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return flush()
}
