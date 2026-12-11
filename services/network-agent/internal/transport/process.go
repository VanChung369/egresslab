package transport

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var ErrProcessIdentity = errors.New("transport process identity unavailable")

var bootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const (
	statStateField     = 0
	statStartTimeField = 19
)

type FileIdentity struct {
	Device uint64
	Inode  uint64
}

type ProcessIdentity struct {
	BootID    string
	PID       int
	StartTime uint64
}

func (p ProcessIdentity) valid() bool {
	return bootIDPattern.MatchString(p.BootID) && p.PID > 0
}

type ProcessRecord struct {
	Owner      Owner
	Process    ProcessIdentity
	Executable FileIdentity
}

func (r ProcessRecord) valid() bool {
	return r.Owner.Valid() && r.Process.valid() && r.Executable != FileIdentity{}
}

func parseBootID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if !bootIDPattern.MatchString(id) {
		return "", ErrProcessIdentity
	}
	return id, nil
}

func parseProcessStat(stat string) (byte, uint64, error) {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, 0, ErrProcessIdentity
	}

	fields := strings.Fields(stat[end+1:])
	if len(fields) <= statStartTimeField || len(fields[statStateField]) != 1 {
		return 0, 0, ErrProcessIdentity
	}

	start, err := strconv.ParseUint(fields[statStartTimeField], 10, 64)
	if err != nil {
		return 0, 0, ErrProcessIdentity
	}
	return fields[statStateField][0], start, nil
}
