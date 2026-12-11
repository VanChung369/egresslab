package transport

import "errors"

var ErrPageSizeUnsupported = errors.New("system page size unsupported by the transport build")

// Artifact is an adapter's pinned executable for one architecture. MaxPageSize is the largest
// system page its build runs on.
type Artifact struct {
	Digest      string
	MaxPageSize int
}

func (a Artifact) supportsPageSize(size int) bool {
	return size > 0 && size&(size-1) == 0 && size <= a.MaxPageSize
}
