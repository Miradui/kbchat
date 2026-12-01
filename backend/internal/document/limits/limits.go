// Package limits defines the shared per-document processing budgets.
package limits

import "errors"

const (
	MaxTextBytes   = 8 << 20
	MaxChunks      = 10000
	MaxVectorBytes = 64 << 20
)

var ErrExceeded = errors.New("document resource limit exceeded")
