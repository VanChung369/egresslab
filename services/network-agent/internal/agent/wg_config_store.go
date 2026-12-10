package agent

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
	"github.com/VanChung369/egresslab/services/network-agent/internal/strictjson"
)

// SealedWireGuardStore encrypts each staged config with AES-256-GCM under a 32-byte key from a separate
// 0600 key file, with the profile, stage ID and any route role as associated data. Root on the VM can
// read the key file.
const (
	sealedStoreVersion  = 1 // legacy stage format
	sealedRouteVersion  = 2
	vaultKeyBytes       = 32
	maxSealedStoreBytes = 4 << 20
	sealedStoreAADLabel = "egresslab/wg-vault/v1"
	renderedConfigCap   = 16 << 10
)

var ErrSealedStoreCorrupt = errors.New("sealed WireGuard store cannot be decrypted or is malformed")

type SealedWireGuardStore struct {
	path string
	aead cipher.AEAD
}

type sealedStoreFile struct {
	Version int                `json:"version"`
	Entries []sealedStoreEntry `json:"entries"`
}

type sealedStoreEntry struct {
	ProfileID  string `json:"profile_id"`
	StageID    string `json:"stage_id"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
	Role       string `json:"role,omitempty"`
}

func (*SealedWireGuardStore) String() string { return "<sealed WireGuard store>" }

// GenerateVaultKeyFile never overwrites an existing file.
func GenerateVaultKeyFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create vault key file: %w", err)
	}

	var key [vaultKeyBytes]byte
	defer clear(key[:])

	if _, err := rand.Read(key[:]); err != nil {
		file.Close()
		os.Remove(path)
		return fmt.Errorf("generate vault key: %w", err)
	}

	err = errors.Join(writeAll(file, key[:]), file.Sync(), file.Close())
	if err != nil {
		os.Remove(path)
		return fmt.Errorf("write vault key file: %w", err)
	}

	if err := syncDir(filepath.Dir(path)); err != nil {
		os.Remove(path)
		return fmt.Errorf("sync vault key directory: %w", err)
	}

	return nil
}

// The key file must already exist, be 0600 and live in a different directory than the data file.
func OpenSealedWireGuardStore(dataPath, keyPath string) (*SealedWireGuardStore, error) {
	dataPath, keyPath = filepath.Clean(dataPath), filepath.Clean(keyPath)

	if dataPath == "." || keyPath == "." || dataPath == keyPath {
		return nil, errors.New("sealed store needs distinct data and key paths")
	}

	if filepath.Dir(dataPath) == filepath.Dir(keyPath) {
		return nil, errors.New("keep the vault key file outside the data directory")
	}

	key, err := readPrivateFile(keyPath, vaultKeyBytes+1)
	if err != nil {
		return nil, fmt.Errorf("read vault key: %w", err)
	}
	defer clear(key)

	if len(key) != vaultKeyBytes {
		return nil, fmt.Errorf("vault key file must contain exactly %d bytes", vaultKeyBytes)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	return &SealedWireGuardStore{path: dataPath, aead: aead}, nil
}

func sealedAAD(profileID, stageID string) []byte {
	return []byte(sealedStoreAADLabel + "\x00" + profileID + "\x00" + stageID)
}

func (key wireGuardStageKey) associatedData(stageID string) []byte {
	aad := sealedAAD(key.profileID, stageID)
	if key.role != "" {
		aad = append(aad, 0)
		aad = append(aad, key.role...)
	}
	return aad
}

// Any malformed or undecryptable entry fails the whole load.
func (s *SealedWireGuardStore) load() (map[wireGuardStageKey]wireGuardStage, error) {
	entries := make(map[wireGuardStageKey]wireGuardStage)

	data, err := readPrivateFile(s.path, maxSealedStoreBytes)
	if errors.Is(err, os.ErrNotExist) {
		return entries, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read sealed store: %w", err)
	}

	// A repeated "entries" would replace the first and merge into its elements.
	if err := strictjson.RejectRepeatedKeys(data); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSealedStoreCorrupt, err)
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	var file sealedStoreFile
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSealedStoreCorrupt, err)
	}

	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data", ErrSealedStoreCorrupt)
	}

	if file.Version != sealedStoreVersion && file.Version != sealedRouteVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrSealedStoreCorrupt, file.Version)
	}

	fail := func(format string, args ...any) (map[wireGuardStageKey]wireGuardStage, error) {
		for _, stage := range entries {
			releaseWireGuardConfig(stage.cfg)
		}

		return nil, fmt.Errorf("%w: "+format, append([]any{ErrSealedStoreCorrupt}, args...)...)
	}

	hasRouteStage := false
	for i, entry := range file.Entries {
		if !profileIDPattern.MatchString(entry.ProfileID) || !stageIDPattern.MatchString(entry.StageID) {
			return fail("entry %d has invalid IDs", i)
		}
		if entry.Role != "" && (file.Version != sealedRouteVersion || !helperauth.ValidRouteStageRole(entry.Role)) {
			return fail("entry %d has an invalid route role", i)
		}
		hasRouteStage = hasRouteStage || entry.Role != ""
		key := wireGuardStageKey{profileID: entry.ProfileID, role: entry.Role}

		if _, dup := entries[key]; dup {
			return fail("entry %d duplicates a profile stage", i)
		}

		nonce, err := base64.StdEncoding.DecodeString(entry.Nonce)
		if err != nil || len(nonce) != s.aead.NonceSize() {
			return fail("entry %d has an invalid nonce", i)
		}

		ciphertext, err := base64.StdEncoding.DecodeString(entry.Ciphertext)
		if err != nil {
			return fail("entry %d has invalid ciphertext encoding", i)
		}

		plain, err := s.aead.Open(nil, nonce, ciphertext, key.associatedData(entry.StageID))
		if err != nil {
			return fail("entry %d does not decrypt with this key", i)
		}

		cfg, err := parseWireGuardBytes(plain)
		clear(plain)

		if err != nil {
			return fail("entry %d: %v", i, err)
		}

		entries[key] = wireGuardStage{id: entry.StageID, cfg: cfg}
	}
	if file.Version == sealedRouteVersion && !hasRouteStage {
		return fail("route store has no route stages")
	}

	return entries, nil
}

func (s *SealedWireGuardStore) save(entries map[wireGuardStageKey]wireGuardStage) error {
	file := sealedStoreFile{Version: sealedStoreVersion, Entries: []sealedStoreEntry{}}

	for key, stage := range entries {
		nonce := make([]byte, s.aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return fmt.Errorf("generate nonce: %w", err)
		}

		plain := renderWireGuardConfig(stage.cfg)
		ciphertext := s.aead.Seal(nil, nonce, plain, key.associatedData(stage.id))
		clear(plain)

		if key.role != "" {
			file.Version = sealedRouteVersion
		}
		file.Entries = append(file.Entries, sealedStoreEntry{
			ProfileID:  key.profileID,
			StageID:    stage.id,
			Nonce:      base64.StdEncoding.EncodeToString(nonce),
			Ciphertext: base64.StdEncoding.EncodeToString(ciphertext),
			Role:       key.role,
		})
	}

	sort.Slice(file.Entries, func(i, j int) bool {
		if file.Entries[i].ProfileID != file.Entries[j].ProfileID {
			return file.Entries[i].ProfileID < file.Entries[j].ProfileID
		}
		return file.Entries[i].Role < file.Entries[j].Role
	})

	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}

	data = append(data, '\n')

	// load refuses a larger file, so writing one would lock the vault on its next open.
	if len(data) > maxSealedStoreBytes {
		return fmt.Errorf("sealed WireGuard store would exceed %d bytes", maxSealedStoreBytes)
	}

	return writePrivateFile(s.path, data)
}

// renderWireGuardConfig appends into one pre-sized buffer, so no reallocation leaves stray key copies;
// the caller must clear the result.
func renderWireGuardConfig(cfg *ImportedWireGuardConfig) []byte {
	out := make([]byte, 0, renderedConfigCap)

	line := func(key string, value []byte) {
		out = append(out, key...)
		out = append(out, " = "...)
		out = append(out, value...)
		out = append(out, '\n')
	}

	list := func(key string, values []string) {
		if len(values) == 0 {
			return
		}

		joined := []byte{}
		for i, value := range values {
			if i > 0 {
				joined = append(joined, ", "...)
			}
			joined = append(joined, value...)
		}

		line(key, joined)
	}

	out = append(out, "[Interface]\n"...)
	line("PrivateKey", cfg.privateKey)

	addresses := make([]string, len(cfg.addresses))
	for i, a := range cfg.addresses {
		addresses[i] = a.String()
	}
	list("Address", addresses)

	dns := make([]string, len(cfg.dns))
	for i, a := range cfg.dns {
		dns[i] = a.String()
	}
	list("DNS", dns)

	if cfg.mtu > 0 {
		line("MTU", []byte(strconv.Itoa(cfg.mtu)))
	}

	out = append(out, "\n[Peer]\n"...)
	line("PublicKey", []byte(cfg.peerPublicKey))

	if len(cfg.peerPresharedKey) != 0 {
		line("PresharedKey", cfg.peerPresharedKey)
	}

	allowed := make([]string, len(cfg.allowedIPs))
	for i, p := range cfg.allowedIPs {
		allowed[i] = p.String()
	}
	list("AllowedIPs", allowed)

	line("Endpoint", []byte(net.JoinHostPort(cfg.endpointHost, strconv.Itoa(int(cfg.endpointPort)))))

	if cfg.keepalive > 0 {
		line("PersistentKeepalive", []byte(strconv.Itoa(int(cfg.keepalive))))
	}

	return out
}
