package control

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Generated credentials come from the controller key and a random rotation nonce.
// Custom credentials are encrypted with a separate per-endpoint key derived from the same signer.
const endpointCredentialDomain = "egresslab/endpoint-credentials/v1\x00"
const customCredentialDomain = "egresslab/endpoint-credentials/custom/v1\x00"
const customCredentialPrefix = "custom-v1:"
const maxCredentialBytes = 255

const (
	endpointCredentialDir  = "endpoint-credentials"
	endpointCredentialLock = "endpoint-credentials.lock"
	endpointServingDir     = "endpoint-serving"
)

var (
	endpointNoncePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

	endpointCredentialLockWait = 10 * time.Second

	ErrEndpointCredentialsBusy    = errors.New("endpoint credentials are locked by another process")
	ErrEndpointCredentialsDamaged = errors.New("the endpoint's credential record is damaged; rotate its credentials")
	ErrEndpointNonceUnsynced      = errors.New("the endpoint's new credentials are in force, but their folder was not synced: a crash could undo them")
	ErrEndpointServed             = errors.New("the endpoint is served; stop it first")
	ErrEndpointPortChanged        = errors.New("the endpoint port changed during startup; start it again")
)

type EndpointCredentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type credentialUse int

const (
	credentialsRead credentialUse = iota
	credentialsRotate
	credentialsServe
)

// LoadEndpointCredentials chooses the endpoint's first nonce if it has none.
func LoadEndpointCredentials(dataDir string, signer LabSigner, endpointID string) (EndpointCredentials, error) {
	credentials, _, err := endpointCredentials(dataDir, signer, endpointID, credentialsRead, 0)
	return credentials, err
}

// RotateEndpointCredentials is refused with ErrEndpointServed while any process serves the endpoint.
func RotateEndpointCredentials(dataDir string, signer LabSigner, endpointID string) (EndpointCredentials, error) {
	credentials, _, err := endpointCredentials(dataDir, signer, endpointID, credentialsRotate, 0)
	return credentials, err
}

// ServedEndpointCredentials also returns the endpoint's serving lock: until the listener closes it,
// no process rotates the credentials or serves the endpoint again. A held lock is ErrEndpointServed.
func ServedEndpointCredentials(dataDir string, signer LabSigner, endpointID string) (EndpointCredentials, io.Closer, error) {
	return ServedEndpointCredentialsForPort(dataDir, signer, endpointID, 0)
}

// ServedEndpointCredentialsForPort rejects a planned listener port that changed before the serving
// lock was acquired. Zero means the caller needs the lock without a listener port.
func ServedEndpointCredentialsForPort(dataDir string, signer LabSigner, endpointID string, port int) (EndpointCredentials, io.Closer, error) {
	credentials, serving, err := endpointCredentials(dataDir, signer, endpointID, credentialsServe, port)
	if err != nil {
		return EndpointCredentials{}, nil, err
	}

	return credentials, serving, nil
}

// endpointCredentials works under the credentials lock: the endpoint must still be stored, and a new
// nonce is written only once its credentials are derived, so a failed signature changes nothing. A
// rotation and a listener take the serving lock under it too; only a listener keeps it.
func endpointCredentials(dataDir string, signer LabSigner, endpointID string, use credentialUse, port int) (EndpointCredentials, *os.File, error) {
	if !ValidEndpointID(endpointID) {
		return EndpointCredentials{}, nil, ErrValidation
	}

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return EndpointCredentials{}, nil, err
	}

	lock, err := lockEndpointCredentials(dataDir, endpointCredentialLockWait)
	if err != nil {
		return EndpointCredentials{}, nil, err
	}
	defer lock.Close()

	// Checked under the lock: a deletion either comes first, or removes the nonce after this.
	if err := requireStoredEndpoint(dataDir, endpointID); err != nil {
		return EndpointCredentials{}, nil, err
	}

	var serving *os.File

	if use != credentialsRead {
		if serving, err = lockEndpointServing(dataDir, endpointID); err != nil {
			return EndpointCredentials{}, nil, err
		}

		// A deletion takes the serving lock before this lock: one that held it while this waited has
		// removed the endpoint by now.
		if err := requireEndpointPort(dataDir, endpointID, port); err != nil {
			_ = serving.Close()
			return EndpointCredentials{}, nil, err
		}
	}

	credentials, err := endpointNonceCredentials(dataDir, signer, endpointID, use == credentialsRotate)

	if serving != nil && (err != nil || use != credentialsServe) {
		_ = serving.Close()
		serving = nil
	}

	return credentials, serving, err
}

func endpointNonceCredentials(dataDir string, signer LabSigner, endpointID string, rotate bool) (EndpointCredentials, error) {
	dir := filepath.Join(dataDir, endpointCredentialDir)
	path := filepath.Join(dir, endpointID)
	nonce := ""

	if !rotate {
		data, err := readStateFile(path)

		switch {
		case err == nil && bytes.HasPrefix(data, []byte(customCredentialPrefix)):
			return openCustomEndpointCredentials(signer, endpointID, data[len(customCredentialPrefix):])
		case err == nil && !endpointNoncePattern.Match(data):
			return EndpointCredentials{}, ErrEndpointCredentialsDamaged
		case err == nil:
			nonce = string(data)
		case !errors.Is(err, os.ErrNotExist):
			return EndpointCredentials{}, err
		}
	}

	fresh := nonce == ""

	if fresh {
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return EndpointCredentials{}, err
		}

		nonce = hex.EncodeToString(raw[:])
	}

	credentials, err := deriveEndpointCredentials(signer, endpointID, nonce)
	if err != nil {
		return EndpointCredentials{}, err
	}

	if fresh {
		if err := writeEndpointCredentialRecord(dataDir, dir, path, nonce); err != nil {
			return EndpointCredentials{}, err
		}
	}

	return credentials, nil
}

func deriveEndpointCredentials(signer LabSigner, endpointID, nonce string) (EndpointCredentials, error) {
	digest, err := endpointCredentialDigest(signer, endpointCredentialDomain+endpointID+"\x00"+nonce)
	if err != nil {
		return EndpointCredentials{}, err
	}
	defer clear(digest[:])

	return EndpointCredentials{Username: hex.EncodeToString(digest[:8]), Password: hex.EncodeToString(digest[8:24])}, nil
}

func endpointCredentialDigest(signer LabSigner, message string) ([sha256.Size]byte, error) {
	signature, err := signer.Sign([]byte(message))
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	defer clear(signature)

	if len(signature) != ed25519.SignatureSize {
		return [sha256.Size]byte{}, errors.New("signer returned an invalid signature")
	}

	return sha256.Sum256(signature), nil
}

func validCustomCredentials(credentials EndpointCredentials) bool {
	valid := func(value string) bool {
		return len(value) > 0 && len(value) <= maxCredentialBytes && utf8.ValidString(value) &&
			!strings.ContainsFunc(value, unicode.IsControl)
	}
	// HTTP CONNECT Basic auth separates the username and password at the first colon.
	return valid(credentials.Username) && valid(credentials.Password) && !strings.Contains(credentials.Username, ":")
}

func customCredentialCipher(signer LabSigner, endpointID string) (cipher.AEAD, error) {
	key, err := endpointCredentialDigest(signer, customCredentialDomain+endpointID)
	if err != nil {
		return nil, err
	}
	defer clear(key[:])
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func writeCustomEndpointCredentials(dataDir string, signer LabSigner, endpointID string, credentials EndpointCredentials) error {
	aead, err := customCredentialCipher(signer, endpointID)
	if err != nil {
		return err
	}
	plain := make([]byte, 1, 1+len(credentials.Username)+len(credentials.Password))
	plain[0] = byte(len(credentials.Username))
	plain = append(plain, credentials.Username...)
	plain = append(plain, credentials.Password...)
	defer clear(plain)

	sealed := aead.Seal(nil, nil, plain, []byte(endpointID))
	dir := filepath.Join(dataDir, endpointCredentialDir)
	return writeEndpointCredentialRecord(dataDir, dir, filepath.Join(dir, endpointID),
		customCredentialPrefix+base64.StdEncoding.EncodeToString(sealed))
}

func openCustomEndpointCredentials(signer LabSigner, endpointID string, encoded []byte) (EndpointCredentials, error) {
	aead, err := customCredentialCipher(signer, endpointID)
	if err != nil {
		return EndpointCredentials{}, err
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(1+2*maxCredentialBytes+aead.Overhead()) {
		return EndpointCredentials{}, ErrEndpointCredentialsDamaged
	}
	sealed := make([]byte, base64.StdEncoding.DecodedLen(len(encoded)))
	n, err := base64.StdEncoding.Decode(sealed, encoded)
	if err != nil {
		return EndpointCredentials{}, ErrEndpointCredentialsDamaged
	}
	plain, err := aead.Open(nil, nil, sealed[:n], []byte(endpointID))
	if err != nil {
		return EndpointCredentials{}, ErrEndpointCredentialsDamaged
	}
	defer clear(plain)

	if len(plain) < 3 || int(plain[0])+1 >= len(plain) {
		return EndpointCredentials{}, ErrEndpointCredentialsDamaged
	}
	boundary := 1 + int(plain[0])
	credentials := EndpointCredentials{Username: string(plain[1:boundary]), Password: string(plain[boundary:])}
	if !validCustomCredentials(credentials) {
		return EndpointCredentials{}, ErrEndpointCredentialsDamaged
	}
	return credentials, nil
}

// lockEndpointServing waits as long as LockProfileRecovery does, for a lock a listener just closed.
func lockEndpointServing(dataDir, endpointID string) (*os.File, error) {
	dir := filepath.Join(dataDir, endpointServingDir)

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	lock, err := lockNamedFileWithin(filepath.Join(dir, endpointID+".lock"), ProfileLockWait, 20*time.Millisecond)
	if errors.Is(err, ErrReservationBusy) {
		return nil, ErrEndpointServed
	}

	return lock, err
}

func lockEndpointCredentials(dataDir string, wait time.Duration) (*os.File, error) {
	path := filepath.Join(dataDir, endpointCredentialLock)

	lock, err := lockNamedFileWithin(path, wait, 20*time.Millisecond)
	switch {
	case errors.Is(err, ErrReservationBusy):
		return nil, ErrEndpointCredentialsBusy
	case err != nil:
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}

	return lock, nil
}

func requireStoredEndpoint(dataDir, endpointID string) error {
	return requireEndpointPort(dataDir, endpointID, 0)
}

func requireEndpointPort(dataDir, endpointID string, port int) error {
	store, err := NewStore(filepath.Join(dataDir, "state.json"))
	if err != nil {
		return err
	}

	for _, endpoint := range store.Endpoints() {
		if endpoint.ID == endpointID {
			if port != 0 && endpoint.Port != port {
				return ErrEndpointPortChanged
			}
			return nil
		}
	}

	return ErrNotFound
}

// writeEndpointCredentialRecord replaces the credential record durably. Once the replace succeeded, a failure to sync is
// ErrEndpointNonceUnsynced: the new credentials are in force, but a crash could still undo them.
func writeEndpointCredentialRecord(dataDir, dir, path, record string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	// Every write syncs the data folder too, so that a folder made by an earlier write whose sync
	// failed is durable before this one is reported.
	if err := syncDir(dataDir); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".credentials-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}

	if _, err := tmp.WriteString(record); err != nil {
		tmp.Close()
		return err
	}

	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}

	if err := tmp.Close(); err != nil {
		return err
	}

	if err := replaceStateFile(tmp.Name(), path); err != nil {
		return err
	}

	// A rotation already reported must survive a crash, or the old password would be valid again.
	if err := syncDir(dir); err != nil {
		return errors.Join(ErrEndpointNonceUnsynced, err)
	}

	return nil
}

// endpointCredentialRemoveWait bounds how long a deletion, which holds the endpoint's serving lock,
// waits for a credentials command.
var endpointCredentialRemoveWait = 2 * time.Second

// removeEndpointCredentials forgets a deleted endpoint's nonce, best effort: a nonce left behind
// (the lock busy past the wait, or a file the platform refuses to delete) is harmless, since an
// endpoint ID is never reused and the nonce alone yields nothing.
func removeEndpointCredentials(dataDir, endpointID string) {
	if !ValidEndpointID(endpointID) {
		return
	}

	if lock, err := lockEndpointCredentials(dataDir, endpointCredentialRemoveWait); err == nil {
		defer lock.Close()
	}

	_ = os.Remove(filepath.Join(dataDir, endpointCredentialDir, endpointID))
}
