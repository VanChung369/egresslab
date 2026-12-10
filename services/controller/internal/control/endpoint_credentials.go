package control

import (
	"bytes"
	"context"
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
	"log"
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

	ErrEndpointCredentialsBusy        = errors.New("endpoint credentials are locked by another process")
	ErrEndpointCredentialsDamaged     = errors.New("the endpoint's credential record is damaged; rotate its credentials")
	ErrEndpointNonceUnsynced          = errors.New("the endpoint's new credentials are in force, but their folder was not synced: a crash could undo them")
	ErrEndpointServed                 = errors.New("the endpoint is served; stop it first")
	ErrEndpointPortChanged            = errors.New("the endpoint port changed during startup; start it again")
	ErrEndpointAuthenticationDisabled = errors.New("the endpoint does not use credentials")
)

type EndpointCredentials struct {
	Username         string `json:"username"`
	Password         string `json:"password"`
	NoAuthentication bool   `json:"-"`
}

type credentialUse int

const (
	credentialsRotate credentialUse = iota
	credentialsServe
)

// LoadEndpointCredentials chooses the endpoint's first nonce if it has none.
func LoadEndpointCredentials(dataDir string, signer LabSigner, endpointID string) (EndpointCredentials, error) {
	return LoadEndpointCredentialsContext(context.Background(), dataDir, signer, endpointID)
}

// Sign outside the credential lock. Before using the result, confirm the endpoint still exists and
// the record is unchanged. A concurrent rotate or first read can require another signature.
func LoadEndpointCredentialsContext(ctx context.Context, dataDir string, signer LabSigner, endpointID string) (EndpointCredentials, error) {
	if !ValidEndpointID(endpointID) {
		return EndpointCredentials{}, ErrValidation
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return EndpointCredentials{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, endpointCredentialLockWait)
	defer cancel()
	dir := filepath.Join(dataDir, endpointCredentialDir)
	path := filepath.Join(dir, endpointID)

	for {
		before, err := readStoredEndpointCredential(ctx, dataDir, endpointID, path)
		if err != nil {
			return EndpointCredentials{}, err
		}
		credentials, record, err := prepareEndpointCredentials(signer, endpointID, before)
		if err != nil {
			return EndpointCredentials{}, err
		}
		current, err := confirmEndpointCredential(ctx, dataDir, endpointID, dir, path, before, record)
		if err != nil {
			return EndpointCredentials{}, err
		}
		if current {
			return credentials, nil
		}
	}
}

func readStoredEndpointCredential(ctx context.Context, dataDir, endpointID, path string) ([]byte, error) {
	lock, err := lockEndpointCredentialsContext(ctx, dataDir, endpointCredentialLockWait)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := requireEndpointPassword(dataDir, endpointID); err != nil {
		return nil, err
	}
	return readEndpointCredentialRecord(path)
}

func confirmEndpointCredential(ctx context.Context, dataDir, endpointID, dir, path string, before []byte, record string) (bool, error) {
	lock, err := lockEndpointCredentialsContext(ctx, dataDir, endpointCredentialLockWait)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if err := requireEndpointPassword(dataDir, endpointID); err != nil {
		return false, err
	}
	current, err := readEndpointCredentialRecord(path)
	if err != nil || (current == nil) != (before == nil) || !bytes.Equal(current, before) {
		return false, err
	}
	if record != "" {
		return true, writeEndpointCredentialRecord(dataDir, dir, path, record)
	}
	return true, nil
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

// Rotation and serving take the serving lock before the credentials lock, as deletion does. Only
// serving keeps it after deriving the credentials.
func endpointCredentials(dataDir string, signer LabSigner, endpointID string, use credentialUse, port int) (EndpointCredentials, *os.File, error) {
	if !ValidEndpointID(endpointID) {
		return EndpointCredentials{}, nil, ErrValidation
	}

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return EndpointCredentials{}, nil, err
	}

	endpoint, err := readCredentialEndpoint(dataDir, endpointID)
	if err != nil {
		return EndpointCredentials{}, nil, err
	}
	if endpoint.NoAuthentication && use != credentialsServe {
		return EndpointCredentials{}, nil, ErrEndpointAuthenticationDisabled
	}

	serving, err := lockEndpointServing(dataDir, endpointID)
	if err != nil {
		return EndpointCredentials{}, nil, err
	}
	defer func() {
		if serving != nil {
			_ = serving.Close()
		}
	}()

	// Once the serving lock is held, the endpoint and its credential can neither be deleted nor
	// rotated. The optimistic read also handles a concurrent first credential lookup.
	endpoint, err = readCredentialEndpoint(dataDir, endpointID)
	if err != nil {
		return EndpointCredentials{}, nil, err
	}
	if port != 0 && endpoint.Port != port {
		return EndpointCredentials{}, nil, ErrEndpointPortChanged
	}
	if use == credentialsRotate {
		if endpoint.NoAuthentication {
			return EndpointCredentials{}, nil, ErrEndpointAuthenticationDisabled
		}
		credentials, err := rotateEndpointCredential(dataDir, signer, endpointID)
		return credentials, nil, err
	}

	credentials := EndpointCredentials{NoAuthentication: endpoint.NoAuthentication}
	if !endpoint.NoAuthentication {
		credentials, err = LoadEndpointCredentials(dataDir, signer, endpointID)
		if err != nil {
			return EndpointCredentials{}, nil, err
		}
	}
	retained := serving
	serving = nil
	return credentials, retained, nil
}

func readEndpointCredentialRecord(path string) ([]byte, error) {
	data, err := readStateFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

func rotateEndpointCredential(dataDir string, signer LabSigner, endpointID string) (EndpointCredentials, error) {
	credentials, record, err := prepareEndpointCredentials(signer, endpointID, nil)
	if err != nil {
		return EndpointCredentials{}, err
	}
	lock, err := lockEndpointCredentials(dataDir, endpointCredentialLockWait)
	if err != nil {
		return EndpointCredentials{}, err
	}
	defer lock.Close()
	dir := filepath.Join(dataDir, endpointCredentialDir)
	if err := writeEndpointCredentialRecord(dataDir, dir, filepath.Join(dir, endpointID), record); err != nil {
		return EndpointCredentials{}, err
	}
	return credentials, nil
}

func prepareEndpointCredentials(signer LabSigner, endpointID string, data []byte) (EndpointCredentials, string, error) {
	if data != nil {
		if bytes.HasPrefix(data, []byte(customCredentialPrefix)) {
			credentials, err := openCustomEndpointCredentials(signer, endpointID, data[len(customCredentialPrefix):])
			return credentials, "", err
		}
		if !endpointNoncePattern.Match(data) {
			return EndpointCredentials{}, "", ErrEndpointCredentialsDamaged
		}
		credentials, err := deriveEndpointCredentials(signer, endpointID, string(data))
		return credentials, "", err
	}

	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return EndpointCredentials{}, "", err
	}
	nonce := hex.EncodeToString(raw[:])
	credentials, err := deriveEndpointCredentials(signer, endpointID, nonce)
	return credentials, nonce, err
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

func sealCustomEndpointCredentials(signer LabSigner, endpointID string, credentials EndpointCredentials) (string, error) {
	aead, err := customCredentialCipher(signer, endpointID)
	if err != nil {
		return "", err
	}
	plain := make([]byte, 1, 1+len(credentials.Username)+len(credentials.Password))
	plain[0] = byte(len(credentials.Username))
	plain = append(plain, credentials.Username...)
	plain = append(plain, credentials.Password...)
	defer clear(plain)

	sealed := aead.Seal(nil, nil, plain, []byte(endpointID))
	return customCredentialPrefix + base64.StdEncoding.EncodeToString(sealed), nil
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
// LockEndpointServing excludes a listener until the caller closes the lock.
func LockEndpointServing(dataDir, endpointID string) (io.Closer, error) {
	if !ValidEndpointID(endpointID) {
		return nil, ErrNotFound
	}
	return lockEndpointServing(dataDir, endpointID)
}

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
	return lockEndpointCredentialsContext(context.Background(), dataDir, wait)
}

func lockEndpointCredentialsContext(ctx context.Context, dataDir string, wait time.Duration) (*os.File, error) {
	path := filepath.Join(dataDir, endpointCredentialLock)

	lock, err := lockNamedFileContext(ctx, path, wait, 20*time.Millisecond)
	switch {
	case errors.Is(err, ErrReservationBusy):
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, errors.Join(ErrEndpointCredentialsBusy, ctx.Err())
		}
		return nil, ErrEndpointCredentialsBusy
	case err != nil:
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}

	return lock, nil
}

func requireStoredEndpoint(dataDir, endpointID string) error {
	_, err := readCredentialEndpoint(dataDir, endpointID)
	return err
}

func requireEndpointPassword(dataDir, endpointID string) error {
	endpoint, err := readCredentialEndpoint(dataDir, endpointID)
	if err == nil && endpoint.NoAuthentication {
		return ErrEndpointAuthenticationDisabled
	}
	return err
}

// StoredEndpointCredentialsExist reports whether a stored endpoint with authentication has a
// credential record. A record of a deleted endpoint does not count.
func StoredEndpointCredentialsExist(dataDir string) (bool, error) {
	store, err := NewStore(filepath.Join(dataDir, "state.json"))
	if err != nil {
		return false, err
	}

	for _, endpoint := range store.Endpoints() {
		if endpoint.NoAuthentication {
			continue
		}

		_, err := os.Stat(filepath.Join(dataDir, endpointCredentialDir, endpoint.ID))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}

	return false, nil
}

func readCredentialEndpoint(dataDir, endpointID string) (ProxyEndpoint, error) {
	store, err := NewStore(filepath.Join(dataDir, "state.json"))
	if err != nil {
		return ProxyEndpoint{}, err
	}

	for _, endpoint := range store.Endpoints() {
		if endpoint.ID == endpointID {
			return endpoint, nil
		}
	}

	return ProxyEndpoint{}, ErrNotFound
}

// writeEndpointCredentialRecord replaces the credential record durably. Once the replace succeeded, a failure to sync is
// ErrEndpointNonceUnsynced: the new credentials are in force, but a crash could still undo them.
func writeEndpointCredentialRecord(dataDir, dir, path, record string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	// Every write syncs the data folder too, so that a folder made by an earlier write whose sync
	// failed is durable before this one is reported.
	if err := syncCredentialDir(dataDir); err != nil {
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

	if err := replaceCredentialRecord(tmp.Name(), path); err != nil {
		return err
	}

	// A rotation already reported must survive a crash, or the old password would be valid again.
	if err := syncCredentialDir(dir); err != nil {
		return errors.Join(ErrEndpointNonceUnsynced, err)
	}

	return nil
}

// endpointCredentialRemoveWait bounds how long a deletion, which holds the endpoint's serving lock,
// waits for a credentials command.
var endpointCredentialRemoveWait = 2 * time.Second

// Replaced by tests.
var (
	replaceCredentialRecord = replaceStateFile
	syncCredentialDir       = syncDir
)

var errCredentialRemovalUnsynced = errors.New("credential record removed, but its folder was not synced")

// removeEndpointCredentialsRecord removes a deleted endpoint's credential record and syncs its folder.
func removeEndpointCredentialsRecord(dataDir, endpointID string) error {
	if !ValidEndpointID(endpointID) {
		return ErrValidation
	}

	lock, err := lockEndpointCredentials(dataDir, endpointCredentialRemoveWait)
	if err != nil {
		return err
	}
	defer lock.Close()

	dir := filepath.Join(dataDir, endpointCredentialDir)

	err = os.Remove(filepath.Join(dir, endpointID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	if err := syncCredentialDir(dir); err != nil {
		return errors.Join(errCredentialRemovalUnsynced, err)
	}

	return nil
}

// removeEndpointCredentials forgets a deleted endpoint's record, best effort: the deletion stands
// either way. A record left behind is harmless, since an endpoint ID is never reused and nothing
// brings an endpoint back from its record.
func removeEndpointCredentials(dataDir, endpointID string) {
	if err := removeEndpointCredentialsRecord(dataDir, endpointID); err != nil {
		log.Printf("endpoint %s: credential record cleanup incomplete: %s", endpointID, credentialCleanupFailure(err))
	}
}

// credentialCleanupFailure names the failure without a path or the record's contents.
func credentialCleanupFailure(err error) string {
	switch {
	case errors.Is(err, ErrEndpointCredentialsBusy):
		return "the credentials lock is busy"
	case errors.Is(err, errCredentialRemovalUnsynced):
		return "the folder was not synced"
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	case errors.Is(err, ErrValidation):
		return "invalid endpoint ID"
	}

	return "the record could not be removed"
}
