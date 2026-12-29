package jmap

import (
	"errors"
	"io"
	"sync/atomic"
)

// maxResponseItems caps the objects and lists in one method response. An
// empty one takes two bytes to send and hundreds in memory, so maxResponseBytes
// alone would let a response take gigabytes.
const maxResponseItems = 500000

// ErrTooMuch means the server sent more than Gofer reads: a response with too
// many items, or more in all than the client's MaxRead.
var ErrTooMuch = errors.New("the JMAP server sent more data than Gofer reads")

// countItems counts the objects and lists in valid JSON, leaving out the
// brackets inside its strings.
func countItems(data []byte) int {
	items, quoted := 0, false
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '\\':
			i++ // Only strings have one, and what follows it is theirs.
		case '"':
			quoted = !quoted
		case '{', '[':
			if !quoted {
				items++
			}
		}
	}
	return items
}

// limitedBody is a response body that counts towards its client's MaxRead.
type limitedBody struct {
	io.ReadCloser
	read *atomic.Int64
	most int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.read.Add(int64(n)) > b.most {
		return n, ErrTooMuch
	}
	return n, err
}
