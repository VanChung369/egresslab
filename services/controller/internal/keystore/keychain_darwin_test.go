//go:build darwin

package keystore

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/secretenv"
)

// Opt-in: CI keychains can be locked and prompt. Run with EGRESSLAB_TEST_KEYCHAIN=1.
func TestKeychainKeyStore(t *testing.T) {
	if os.Getenv("EGRESSLAB_TEST_KEYCHAIN") != "1" {
		t.Skip("set EGRESSLAB_TEST_KEYCHAIN=1 to use the login Keychain")
	}

	dir := t.TempDir()

	store, err := platformStore(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}

	account := store.(keychainStore).account
	t.Cleanup(func() {
		_ = exec.Command(securityPath, "delete-generic-password", "-a", account, "-s", keychainService).Run()
	})

	keys := seedKeyStore{store}

	if _, err := keys.PublicKey(); !errors.Is(err, ErrNoKey) {
		t.Fatalf("before init: %v", err)
	}

	if err := keys.Initialize(); err != nil {
		t.Fatal(err)
	}

	public, err := keys.PublicKey()
	if err != nil {
		t.Fatal(err)
	}

	signature, err := keys.Sign([]byte("message"))
	if err != nil || !ed25519.Verify(public, []byte("message"), signature) {
		t.Fatalf("signature: %v", err)
	}

	if err := keys.Initialize(); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("existing key replaced: %v", err)
	}

	if again, err := keys.PublicKey(); err != nil || string(again) != string(public) {
		t.Fatalf("key changed: %v", err)
	}
}

const (
	lockedKeychainEnv     = "EGRESSLAB_TEST_LOCKED_KEYCHAIN"
	lockedKeychainPassEnv = "EGRESSLAB_TEST_LOCKED_KEYCHAIN_PASSWORD_FILE"
)

func lockedOutcome(err error) string {
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return "succeeded"
	case errors.Is(err, ErrNoKey):
		return "ErrNoKey"
	case errors.As(err, &exitErr) && exitErr.ExitCode() == -1:
		return "timeout"
	case errors.As(err, &exitErr):
		return fmt.Sprintf("exit %d", exitErr.ExitCode())
	default:
		return "error"
	}
}

func securityRun(ctx context.Context, stdin []byte, args ...string) error {
	cmd := securityCommand(ctx, args...)
	cmd.Stdin = bytes.NewReader(stdin)
	return cmd.Run()
}

// Opt-in, on a disposable Keychain only: it must be the default keychain and not a login keychain.
func TestKeychainKeyStoreLocked(t *testing.T) {
	keychain, passwordFile := os.Getenv(lockedKeychainEnv), os.Getenv(lockedKeychainPassEnv)
	if keychain == "" || passwordFile == "" {
		t.Skipf("set %s and %s to lock a disposable Keychain", lockedKeychainEnv, lockedKeychainPassEnv)
	}
	if strings.HasPrefix(filepath.Base(keychain), "login.") {
		t.Fatal("refusing to lock a login Keychain")
	}
	current, err := securityCommand(t.Context(), "default-keychain", "-d", "user").Output()
	if err != nil || strings.Trim(strings.TrimSpace(string(current)), `"`) != keychain {
		t.Fatalf("%s is not the default keychain: %v", keychain, err)
	}
	password, err := os.ReadFile(passwordFile)
	if err != nil {
		t.Fatal(err)
	}
	password = bytes.TrimSpace(password)
	unlock := append(append([]byte("unlock-keychain -p "), password...), []byte(" "+keychain+"\n")...)
	t.Cleanup(func() { clear(unlock) })
	clear(password)

	store, err := platformStore(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	account := store.(keychainStore).account
	t.Cleanup(func() {
		_ = securityRun(context.Background(), unlock, "-i")
		_ = securityRun(context.Background(), nil, "delete-generic-password", "-a", account, "-s", keychainService)
	})
	keys := seedKeyStore{store}
	message := []byte("locked keychain acceptance")

	if err := keys.Initialize(); err != nil {
		t.Fatalf("phase 1 initialize: %v", err)
	}
	public, err := keys.PublicKey()
	if err != nil {
		t.Fatalf("phase 2 public key: %v", err)
	}
	t.Logf("phase 2 fingerprint %x", ed25519.PublicKey(public)[:8])
	if signature, err := keys.Sign(message); err != nil || !ed25519.Verify(public, message, signature) {
		t.Fatalf("phase 3 sign: %v", err)
	}

	if err := securityRun(t.Context(), nil, "lock-keychain", keychain); err != nil {
		t.Fatalf("phase 4 lock: %v", err)
	}
	if err := securityRun(t.Context(), nil, "show-keychain-info", keychain); err == nil {
		t.Fatal("phase 4: the Keychain still answers as unlocked")
	}
	t.Log("phase 4 locked")

	start := time.Now()
	_, err = keys.PublicKey()
	t.Logf("phase 5 public key: %s after %s", lockedOutcome(err), time.Since(start).Round(time.Second))
	if err == nil || errors.Is(err, ErrNoKey) {
		t.Fatalf("phase 5: a locked Keychain must refuse, not succeed or report no key: %v", err)
	}

	start = time.Now()
	_, err = keys.Sign(message)
	t.Logf("phase 6 sign: %s after %s", lockedOutcome(err), time.Since(start).Round(time.Second))
	if err == nil || errors.Is(err, ErrNoKey) {
		t.Fatalf("phase 6: %v", err)
	}

	start = time.Now()
	err = keys.Initialize()
	t.Logf("phase 7 initialize: %s after %s", lockedOutcome(err), time.Since(start).Round(time.Second))
	if err == nil || errors.Is(err, ErrNoKey) {
		t.Fatalf("phase 7: a locked Keychain must refuse a new key: %v", err)
	}

	if err := securityRun(t.Context(), unlock, "-i"); err != nil {
		t.Fatalf("phase 8 unlock: %v", err)
	}
	if err := securityRun(t.Context(), nil, "show-keychain-info", keychain); err != nil {
		t.Fatalf("phase 8: the Keychain is still locked: %v", err)
	}
	t.Log("phase 8 unlocked")

	again, err := keys.PublicKey()
	if err != nil || !bytes.Equal(again, public) {
		t.Fatalf("phase 9: the key changed or cannot be read: %v", err)
	}
	t.Logf("phase 9 fingerprint %x", ed25519.PublicKey(again)[:8])
	if signature, err := keys.Sign(message); err != nil || !ed25519.Verify(public, message, signature) {
		t.Fatalf("phase 10 sign: %v", err)
	}
	t.Log("phase 10 signature valid")
}

func TestSecurityCommandDropsControllerSecrets(t *testing.T) {
	t.Setenv(secretenv.AgentToken, "agent-secret")
	t.Setenv(secretenv.ControlToken, "control-secret")

	cmd := securityCommand(t.Context(), "help")
	if cmd.Env == nil {
		t.Fatal("security inherits the controller's environment")
	}
	for _, entry := range cmd.Env {
		if strings.HasPrefix(entry, secretenv.AgentToken+"=") || strings.HasPrefix(entry, secretenv.ControlToken+"=") {
			t.Fatal("security receives a controller secret")
		}
	}
}
