//go:build darwin

package keystore

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/secretenv"
)

// Verified on macOS 15.3.2 with an unlocked login Keychain and a locked throwaway one, which refuses at once.
const (
	backendName     = "macOS login Keychain"
	keychainService = "dev.egresslab.controller-signing"
	securityPath    = "/usr/bin/security"
	maxSecurityOut  = 4096
	securityTimeout = 15 * time.Second
)

type keychainStore struct {
	ctx     context.Context
	account string
}

func platformStore(ctx context.Context, dataDir string) (seedStore, error) {
	if !filepath.IsAbs(dataDir) {
		return nil, errors.New("data directory must be absolute")
	}

	// One item per data directory; hex keeps the account free of spaces for "security -i".
	digest := sha256.Sum256([]byte(filepath.Clean(dataDir)))

	return keychainStore{ctx: ctx, account: "data-" + hex.EncodeToString(digest[:16])}, nil
}

type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxSecurityOut {
		return 0, errors.New("security output too large")
	}

	return b.Buffer.Write(p)
}

// newSecretBuffer is sized up front so the secret is never copied into a grown buffer.
func newSecretBuffer() *limitedBuffer {
	b := &limitedBuffer{}
	b.Grow(maxSecurityOut)

	return b
}

func securityCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, securityPath, args...)
	cmd.Env = secretenv.Inherited()
	return cmd
}

func (s keychainStore) load() ([]byte, error) {
	stdout, stderr := newSecretBuffer(), &limitedBuffer{}
	defer func() { clear(stdout.Bytes()) }()

	// A locked Keychain can wait for a confirmation that never comes.
	ctx, cancel := context.WithTimeout(s.ctx, securityTimeout)
	defer cancel()

	cmd := securityCommand(ctx, "find-generic-password", "-a", s.account, "-s", keychainService, "-w")
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && (exitErr.ExitCode() == 44 || strings.Contains(stderr.String(), "could not be found")) {
			return nil, ErrNoKey
		}

		return nil, fmt.Errorf("read signing key from Keychain: %w", err)
	}

	encoded := bytes.TrimSuffix(stdout.Bytes(), []byte("\n"))
	if len(encoded) != hex.EncodedLen(ed25519.SeedSize) {
		return nil, errors.New("invalid signing key in Keychain")
	}

	seed := make([]byte, ed25519.SeedSize)
	if _, err := hex.Decode(seed, encoded); err != nil {
		clear(seed)
		return nil, errors.New("invalid signing key encoding in Keychain")
	}

	return seed, nil
}

// create passes the secret on stdin ("security -i"), never in argv. Without -U, security refuses
// to replace an existing item. Interactive mode may exit 0 after a failed command, so the result
// is checked by reading the item back.
func (s keychainStore) create(seed []byte) error {
	if existing, err := s.load(); err == nil {
		clear(existing)
		return ErrKeyExists
	} else if !errors.Is(err, ErrNoKey) {
		return err
	}

	command := []byte(fmt.Sprintf("add-generic-password -a %s -s %s -w ", s.account, keychainService))
	command = hex.AppendEncode(command, seed)
	command = append(command, '\n')
	defer clear(command)

	output := newSecretBuffer()
	defer func() { clear(output.Bytes()) }()

	ctx, cancel := context.WithTimeout(s.ctx, securityTimeout)
	defer cancel()

	cmd := securityCommand(ctx, "-i")
	cmd.Stdin = bytes.NewReader(command)
	cmd.Stdout = output
	cmd.Stderr = output

	runErr := cmd.Run()

	stored, err := s.load()
	if err != nil {
		return errors.Join(fmt.Errorf("the Keychain did not store the signing key: %w", err), runErr)
	}
	defer clear(stored)

	// Another process stored its key between the check and the add: the same answer as the check's.
	if !bytes.Equal(stored, seed) {
		return fmt.Errorf("%w: the Keychain holds a different signing key", ErrKeyExists)
	}

	return nil
}
