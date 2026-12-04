package helperauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"sync"
	"time"
)

// ErrAuthorizationClockUnsafe is returned for every capability while the wall clock reads earlier than
// the latest second seen; authorization resumes once the clock catches up.
var ErrAuthorizationClockUnsafe = fmt.Errorf(
	"%w: helper clock behind the latest time seen",
	ErrInvalidCapability,
)

var (
	verifierLogs   = make(chan string, 8)
	verifierLogger sync.Once
)

// logDetached never blocks the verifier, which logs under its lock: a stalled sink drops lines.
func logDetached(format string, args ...any) {
	verifierLogger.Do(func() {
		go func() {
			for line := range verifierLogs {
				log.Print(line)
			}
		}()
	})

	select {
	case verifierLogs <- fmt.Sprintf(format, args...):
	default:
	}
}

// A helper makes a new ID at every start, so capabilities minted for an earlier process are refused
// even before they expire.
func NewHelperID() (string, error) {
	var random [16]byte

	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("generate helper epoch: %w", err)
	}

	return "helper_" + hex.EncodeToString(random[:]), nil
}

func ValidHelperID(id string) bool {
	return helperPattern.MatchString(id)
}

// publicKeySHA256 is the hex SHA-256 of the raw public key; the key itself is never returned.
func (v *Verifier) Identity() (helperID, publicKeySHA256 string) {
	if v == nil {
		return "", ""
	}

	digest := sha256.Sum256(v.key)

	return v.helperID, hex.EncodeToString(digest[:])
}

// checkedTimeLocked needs v.mu. The latest second is never lowered, and nonces are pruned only at
// times recorded here, so a pruned nonce could only look valid again at an earlier time, which is refused.
func (v *Verifier) checkedTimeLocked() (time.Time, error) {
	now := v.now()
	seconds := now.Unix()

	if seconds <= 0 || (v.lastWall != 0 && seconds < v.lastWall) {
		if !v.clockBehind {
			v.clockBehind = true
			v.logf("Authorization paused: the wall clock went back %ds behind the latest time seen; "+
				"capabilities are refused until it catches up", v.lastWall-seconds)
		}

		return time.Time{}, ErrAuthorizationClockUnsafe
	}

	if v.clockBehind {
		v.clockBehind = false
		v.logf("Authorization resumed: the wall clock caught up")
	}

	v.lastWall = seconds

	return now, nil
}
