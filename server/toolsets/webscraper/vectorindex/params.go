package vectorindex

import (
	"cmp"
	"errors"
	"fmt"
	"unicode/utf8"
)

// Defaults of the indexing tools' arguments.
const (
	defaultChunkSize    = 1000
	defaultChunkOverlap = 200
	defaultMaxResults   = 4
)

// ChunkParams applies the defaults to the chunk_size and chunk_overlap
// arguments (overlap is a pointer: 0 is a valid value) and validates them.
func ChunkParams(size int, overlap *int) (int, int, error) {
	size = cmp.Or(size, defaultChunkSize)
	ov := defaultChunkOverlap
	if overlap != nil {
		ov = *overlap
	}
	if size < 100 || size > 4000 {
		return 0, 0, errors.New("validation error: chunk_size must be between 100 and 4000")
	}
	if ov < 0 || ov > 1000 {
		return 0, 0, errors.New("validation error: chunk_overlap must be between 0 and 1000")
	}
	if ov >= size {
		return 0, 0, fmt.Errorf("validation error: chunk_overlap (%d) must be smaller than chunk_size (%d)", ov, size)
	}
	return size, ov, nil
}

// QueryParams validates the query and max_results arguments and returns
// the result count.
func QueryParams(query string, maxResults int) (int, error) {
	if n := utf8.RuneCountInString(query); n < 1 || n > 500 {
		return 0, errors.New("validation error: query must be 1 to 500 characters")
	}
	maxResults = cmp.Or(maxResults, defaultMaxResults)
	if maxResults < 1 || maxResults > 10 {
		return 0, errors.New("validation error: max_results must be between 1 and 10")
	}
	return maxResults, nil
}
