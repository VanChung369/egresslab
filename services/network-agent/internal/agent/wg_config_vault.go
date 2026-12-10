package agent

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"sync"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

var stageIDPattern = regexp.MustCompile(`^wgstage_[0-9a-f]{32}$`)

var (
	ErrWGVaultClosed   = errors.New("WireGuard vault is closed")
	ErrWGStageNotFound = errors.New("staged WireGuard configuration not found")
	ErrWGConfigRefused = errors.New("WireGuard config refused")
)

const redactedWGVault = "<WireGuard config vault: redacted>"

type WireGuardStageStatus struct {
	StageID      string                 `json:"stage_id"`
	ProfileID    string                 `json:"profile_id"`
	State        string                 `json:"state"`
	Config       WireGuardImportSummary `json:"config"`
	NetworkReady bool                   `json:"network_ready"`
	Role         string                 `json:"role,omitempty"`
}

type wireGuardStageKey struct {
	profileID string
	role      string // empty for a legacy single-hop stage
}

type wireGuardStage struct {
	id  string
	cfg *ImportedWireGuardConfig
}

// WireGuardConfigVault must never be exposed over HTTP; JSON and fmt output stay redacted.
type WireGuardConfigVault struct {
	mu      sync.RWMutex
	closed  bool
	entries map[wireGuardStageKey]wireGuardStage
	store   *SealedWireGuardStore
}

func NewWireGuardConfigVault() *WireGuardConfigVault {
	return &WireGuardConfigVault{entries: make(map[wireGuardStageKey]wireGuardStage)}
}

func OpenPersistentWireGuardConfigVault(store *SealedWireGuardStore) (*WireGuardConfigVault, error) {
	if store == nil {
		return nil, errors.New("nil sealed store")
	}

	entries, err := store.load()
	if err != nil {
		return nil, err
	}

	return &WireGuardConfigVault{entries: entries, store: store}, nil
}

// The in-memory map changes only after persistLocked succeeds, so memory and disk never disagree.
func (v *WireGuardConfigVault) persistLocked(next map[wireGuardStageKey]wireGuardStage) error {
	if v.store == nil {
		return nil
	}

	if err := v.store.save(next); err != nil {
		return fmt.Errorf("persist WireGuard vault: %w", err)
	}

	return nil
}

func (*WireGuardConfigVault) String() string {
	return redactedWGVault
}

func (*WireGuardConfigVault) GoString() string {
	return redactedWGVault
}

func (*WireGuardConfigVault) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, redactedWGVault)
}

func (*WireGuardConfigVault) MarshalJSON() ([]byte, error) {
	return nil, errors.New("WireGuard vault must not be serialized")
}

func (v *WireGuardConfigVault) StageFile(profileID, path string) (WireGuardStageStatus, error) {
	return v.stage(wireGuardStageKey{profileID: profileID}, func() (*ImportedWireGuardConfig, error) {
		return LoadWireGuardConfig(path)
	}, nil)
}

// StageManagedFile checks compatibility first: an incompatible file never replaces the current stage.
func (v *WireGuardConfigVault) StageManagedFile(profileID, path string) (WireGuardStageStatus, error) {
	return v.stage(wireGuardStageKey{profileID: profileID}, func() (*ImportedWireGuardConfig, error) {
		return LoadWireGuardConfig(path)
	}, checkManaged)
}

// StageManagedConfig neither keeps nor clears data; the caller clears it.
func (v *WireGuardConfigVault) StageManagedConfig(profileID string, data []byte) (WireGuardStageStatus, error) {
	return v.stageManagedConfig(wireGuardStageKey{profileID: profileID}, data)
}

func (v *WireGuardConfigVault) StageRouteConfig(profileID, role string, data []byte) (WireGuardStageStatus, error) {
	if !helperauth.ValidRouteStageRole(role) {
		return WireGuardStageStatus{}, ErrWGConfigRefused
	}
	return v.stageManagedConfig(wireGuardStageKey{profileID: profileID, role: role}, data)
}

func (v *WireGuardConfigVault) stageManagedConfig(key wireGuardStageKey, data []byte) (WireGuardStageStatus, error) {
	return v.stage(key, func() (*ImportedWireGuardConfig, error) {
		cfg, err := ParseWireGuardConfig(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrWGConfigRefused, err)
		}

		return cfg, nil
	}, func(cfg *ImportedWireGuardConfig) error {
		if err := checkManaged(cfg); err != nil {
			return err
		}
		if key.role == helperauth.StageRoleExit {
			if _, err := exitEndpoint(cfg); err != nil {
				return fmt.Errorf("%w: %w", ErrWGConfigRefused, err)
			}
		}
		return nil
	})
}

func checkManaged(cfg *ImportedWireGuardConfig) error {
	if _, err := planManagedVPNTunnel(cfg); err != nil {
		return fmt.Errorf("%w: %w", ErrWGConfigRefused, err)
	}

	return nil
}

func (v *WireGuardConfigVault) stage(key wireGuardStageKey, load func() (*ImportedWireGuardConfig, error),
	check func(*ImportedWireGuardConfig) error) (WireGuardStageStatus, error) {
	if v == nil {
		return WireGuardStageStatus{}, errors.New("nil WireGuard vault")
	}

	if !profileIDPattern.MatchString(key.profileID) {
		return WireGuardStageStatus{}, errors.New("invalid profile ID")
	}

	v.mu.RLock()
	closed := v.closed
	v.mu.RUnlock()

	if closed {
		return WireGuardStageStatus{}, ErrWGVaultClosed
	}

	cfg, err := load()
	if err != nil {
		return WireGuardStageStatus{}, err
	}

	if check != nil {
		if err := check(cfg); err != nil {
			releaseWireGuardConfig(cfg)
			return WireGuardStageStatus{}, err
		}
	}

	var randomID [16]byte
	if _, err := rand.Read(randomID[:]); err != nil {
		releaseWireGuardConfig(cfg)
		return WireGuardStageStatus{}, errors.New("cannot generate stage ID")
	}

	record := wireGuardStage{id: "wgstage_" + hex.EncodeToString(randomID[:]), cfg: cfg}

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.closed {
		releaseWireGuardConfig(cfg)
		return WireGuardStageStatus{}, ErrWGVaultClosed
	}

	next := make(map[wireGuardStageKey]wireGuardStage, len(v.entries)+1)
	for id, current := range v.entries {
		next[id] = current
	}
	next[key] = record
	if err := v.persistLocked(next); err != nil {
		releaseWireGuardConfig(cfg)
		return WireGuardStageStatus{}, err
	}

	if old, ok := v.entries[key]; ok {
		releaseWireGuardConfig(old.cfg)
	}

	v.entries = next

	return v.stageStatus(key, record), nil
}

func (v *WireGuardConfigVault) stageStatus(key wireGuardStageKey, record wireGuardStage) WireGuardStageStatus {
	state := "staged_in_memory"
	if v.store != nil {
		state = "staged_encrypted_at_rest"
	}

	return WireGuardStageStatus{
		StageID:   record.id,
		ProfileID: key.profileID,
		State:     state,
		Config:    record.cfg.Summary(),
		Role:      key.role,
	}
}

func (v *WireGuardConfigVault) Status(profileID string) (WireGuardStageStatus, error) {
	return v.status(wireGuardStageKey{profileID: profileID})
}

func (v *WireGuardConfigVault) RouteStageStatus(profileID, role string) (WireGuardStageStatus, error) {
	if !helperauth.ValidRouteStageRole(role) {
		return WireGuardStageStatus{}, ErrWGStageNotFound
	}
	return v.status(wireGuardStageKey{profileID: profileID, role: role})
}

func (v *WireGuardConfigVault) status(key wireGuardStageKey) (WireGuardStageStatus, error) {
	if v == nil {
		return WireGuardStageStatus{}, errors.New("nil WireGuard vault")
	}

	v.mu.RLock()
	defer v.mu.RUnlock()

	if v.closed {
		return WireGuardStageStatus{}, ErrWGVaultClosed
	}

	entry, ok := v.entries[key]
	if !ok {
		return WireGuardStageStatus{}, ErrWGStageNotFound
	}

	return v.stageStatus(key, entry), nil
}

func (v *WireGuardConfigVault) List() ([]WireGuardStageStatus, error) {
	if v == nil {
		return nil, errors.New("nil WireGuard vault")
	}

	v.mu.RLock()
	defer v.mu.RUnlock()

	if v.closed {
		return nil, ErrWGVaultClosed
	}

	out := make([]WireGuardStageStatus, 0, len(v.entries))
	for key, entry := range v.entries {
		out = append(out, v.stageStatus(key, entry))
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].ProfileID != out[j].ProfileID {
			return out[i].ProfileID < out[j].ProfileID
		}
		return out[i].Role < out[j].Role
	})

	return out, nil
}

func (v *WireGuardConfigVault) Revoke(profileID string) error {
	if v == nil {
		return errors.New("nil WireGuard vault")
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.closed {
		return ErrWGVaultClosed
	}

	return v.revokeLocked(profileID)
}

// revokeLocked removes every stage of the profile; the caller holds the write lock on an open vault.
func (v *WireGuardConfigVault) revokeLocked(profileID string) error {
	next := make(map[wireGuardStageKey]wireGuardStage, len(v.entries))
	for key, entry := range v.entries {
		if key.profileID != profileID {
			next[key] = entry
		}
	}
	if len(next) == len(v.entries) {
		return ErrWGStageNotFound
	}

	if err := v.persistLocked(next); err != nil {
		return err
	}

	for key, entry := range v.entries {
		if key.profileID == profileID {
			releaseWireGuardConfig(entry.cfg)
		}
	}
	v.entries = next

	return nil
}

func (v *WireGuardConfigVault) Close() {
	if v == nil {
		return
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.closed {
		return
	}

	for profileID, entry := range v.entries {
		releaseWireGuardConfig(entry.cfg)
		delete(v.entries, profileID)
	}

	v.closed = true
}

// releaseWireGuardConfig cannot guarantee erasure: the kernel and wg(8) keep their own copies, the Go
// runtime may have copied stack frames, and memory is not locked against swap or core dumps. Within
// this process, no string copy of a private or preshared key is ever created.
func releaseWireGuardConfig(cfg *ImportedWireGuardConfig) {
	if cfg == nil {
		return
	}

	clear(cfg.privateKey)
	clear(cfg.peerPresharedKey)
	clear(cfg.addresses)
	clear(cfg.dns)
	clear(cfg.allowedIPs)

	*cfg = ImportedWireGuardConfig{}
}

// useVPNStage lends the exact staged config to an internal runtime operation, under the read lock.
// The callback must not modify or retain cfg, or call another vault method.
func (v *WireGuardConfigVault) useVPNStage(profileID, stageID string, use func(*ImportedWireGuardConfig) error) error {
	if v == nil || use == nil {
		return errors.New("invalid vault operation")
	}

	if !profileIDPattern.MatchString(profileID) || !stageIDPattern.MatchString(stageID) {
		return ErrWGStageNotFound
	}

	v.mu.RLock()
	defer v.mu.RUnlock()

	if v.closed {
		return ErrWGVaultClosed
	}

	entry, ok := v.entries[wireGuardStageKey{profileID: profileID}]
	if !ok || entry.id != stageID {
		return ErrWGStageNotFound
	}

	if _, err := planManagedVPNTunnel(entry.cfg); err != nil {
		return err
	}

	return use(entry.cfg)
}

// Both stage IDs are checked under the same read lock, so a connect cannot borrow a mixed pair
// while the profile's stages change.
func (v *WireGuardConfigVault) useRouteStages(profileID, entryID, exitID string,
	use func(*ImportedWireGuardConfig, *ImportedWireGuardConfig) error) error {
	if v == nil || use == nil {
		return errors.New("invalid vault operation")
	}
	if !profileIDPattern.MatchString(profileID) || !stageIDPattern.MatchString(entryID) ||
		!stageIDPattern.MatchString(exitID) || entryID == exitID {
		return ErrWGStageNotFound
	}

	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.closed {
		return ErrWGVaultClosed
	}

	entry, entryOK := v.entries[wireGuardStageKey{profileID: profileID, role: helperauth.StageRoleEntry}]
	exit, exitOK := v.entries[wireGuardStageKey{profileID: profileID, role: helperauth.StageRoleExit}]
	if !entryOK || !exitOK || entry.id != entryID || exit.id != exitID {
		return ErrWGStageNotFound
	}
	return use(entry.cfg, exit.cfg)
}
