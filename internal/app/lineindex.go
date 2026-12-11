package app

import (
	"bytes"
	"sort"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

// lineIndex holds the byte offset of every newline in one source, so many
// extents of the same file convert to line ranges without each recounting
// the file from its first byte. It answers exactly what lineRange does.
type lineIndex []int

func newLineIndex(src []byte) lineIndex {
	idx := make(lineIndex, 0, bytes.Count(src, []byte{'\n'}))
	for off := 0; ; off++ {
		i := bytes.IndexByte(src[off:], '\n')
		if i < 0 {
			return idx
		}
		off += i
		idx = append(idx, off)
	}
}

func (idx lineIndex) lineRange(ext resolve.Extent) (start, end int) {
	endOffset := ext.End
	if endOffset > ext.Start {
		endOffset--
	}
	return idx.newlinesBefore(ext.Start) + 1, idx.newlinesBefore(endOffset) + 1
}

func (idx lineIndex) newlinesBefore(offset uint) int {
	return sort.SearchInts(idx, int(offset)) //nolint:gosec // an extent offset lies within a source already held in memory
}
