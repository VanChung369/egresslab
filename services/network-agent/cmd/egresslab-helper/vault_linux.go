//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperipc"
)

// vaultLayout fixes every vault path; nothing reaches the helper as a path from a client.
type vaultLayout struct {
	keyDir  string
	dataDir string
	root    string // directories are checked from the vault up to and including root
	owner   uint32
}

var managedLayout = vaultLayout{keyDir: "/etc/egresslab/vault", dataDir: "/var/lib/egresslab/vault", root: "/", owner: 0}

func (l vaultLayout) keyPath() string    { return filepath.Join(l.keyDir, "wg-vault.key") }
func (l vaultLayout) dataPath() string   { return filepath.Join(l.dataDir, "wg-vault.json") }
func (l vaultLayout) lockPath() string   { return filepath.Join(l.dataDir, "vault.lock") }
func (l vaultLayout) importPath() string { return filepath.Join(l.dataDir, "import.conf") }

type managedVault struct {
	*agent.WireGuardConfigVault
	lock *os.File
}

func (l vaultLayout) checkDir(path string) error {
	if err := checkDirChain(path, l.root, l.owner); err != nil {
		return fmt.Errorf("unsafe vault directory: %w", err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return err
	}

	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("vault directory must be mode 0700: %s", path)
	}

	return nil
}

func (l vaultLayout) validateFile(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)

	if !ok || !info.Mode().IsRegular() || stat.Uid != l.owner || stat.Nlink != 1 || info.Mode().Perm() != 0o600 {
		return errors.New("vault file must be root-owned, regular, mode 0600, without hard links")
	}

	return nil
}

func (l vaultLayout) fileExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if err := l.validateFile(info); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}

	return true, nil
}

// lock takes the exclusive flock shared by the helper and the offline admin commands. The kernel
// releases it when the holder exits, crash included; never remove vault.lock to get around it.
func (l vaultLayout) lock() (*os.File, error) {
	for _, dir := range []string{l.keyDir, l.dataDir} {
		if err := l.checkDir(dir); err != nil {
			return nil, err
		}
	}

	file, err := os.OpenFile(l.lockPath(), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}

	info, err := file.Stat()
	if err == nil {
		err = l.validateFile(info)
	}

	if err != nil {
		file.Close()
		return nil, err
	}

	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, errors.New("vault is in use; stop the helper before changing configs")
	}

	return file, nil
}

func (l vaultLayout) initialize() error {
	lock, err := l.lock()
	if err != nil {
		return err
	}
	defer lock.Close()

	for _, path := range []string{l.keyPath(), l.dataPath()} {
		exists, err := l.fileExists(path)
		if err != nil {
			return err
		}

		if exists {
			return errors.New("vault already initialized, or existing data needs recovery")
		}
	}

	return agent.GenerateVaultKeyFile(l.keyPath())
}

func (l vaultLayout) open() (*managedVault, error) {
	lock, err := l.lock()
	if err != nil {
		return nil, err
	}

	vault, err := l.openContents()
	if err != nil {
		_ = lock.Close()
		return nil, err
	}

	return &managedVault{WireGuardConfigVault: vault, lock: lock}, nil
}

// openContents reads the vault without taking its lock: the caller already holds it.
func (l vaultLayout) openContents() (*agent.WireGuardConfigVault, error) {
	for _, dir := range []string{l.keyDir, l.dataDir} {
		if err := l.checkDir(dir); err != nil {
			return nil, err
		}
	}

	exists, err := l.fileExists(l.keyPath())
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, errors.New("vault key missing; run vault-init")
	}

	if _, err := l.fileExists(l.dataPath()); err != nil {
		return nil, err
	}

	store, err := agent.OpenSealedWireGuardStore(l.dataPath(), l.keyPath())
	if err != nil {
		return nil, err
	}

	return agent.OpenPersistentWireGuardConfigVault(store)
}

func (v *managedVault) Close() {
	v.WireGuardConfigVault.Close()
	_ = v.lock.Close()
}

func (v *managedVault) readStage(profileID string) (helperipc.StageInfo, error) {
	return stageMetadata(v.Status(profileID))
}

func (v *managedVault) readRouteStage(profileID, role string) (helperipc.StageInfo, error) {
	return stageMetadata(v.RouteStageStatus(profileID, role))
}

func stageMetadata(status agent.WireGuardStageStatus, err error) (helperipc.StageInfo, error) {
	if errors.Is(err, agent.ErrWGStageNotFound) {
		return helperipc.StageInfo{}, helperipc.ErrStageNotFound
	}
	if err != nil {
		return helperipc.StageInfo{}, err
	}

	if status.State != "staged_encrypted_at_rest" {
		return helperipc.StageInfo{}, errors.New("unexpected vault storage state")
	}

	// The IPC field keeps its name (vpn_lab_compatible); for the helper it means the managed tunnel.
	return helperipc.StageInfo{
		ProfileID:  status.ProfileID,
		StageID:    status.StageID,
		Compatible: status.Config.ManagedVPNCompatible,
		Role:       status.Role,
	}, nil
}

// stageConfig answers only that a config was refused, never why: the importer's reasons stay with the
// offline vault-stage.
func (v *managedVault) stageConfig(profileID string, config []byte) (helperipc.StageInfo, error) {
	return stagedConfigMetadata(v.StageManagedConfig(profileID, config))
}

func (v *managedVault) stageRouteConfig(profileID, role string, config []byte) (helperipc.StageInfo, error) {
	return stagedConfigMetadata(v.StageRouteConfig(profileID, role, config))
}

func stagedConfigMetadata(status agent.WireGuardStageStatus, err error) (helperipc.StageInfo, error) {
	if errors.Is(err, agent.ErrWGConfigRefused) {
		return helperipc.StageInfo{}, helperipc.ErrConfigRefused
	}
	return stageMetadata(status, err)
}

const vaultAdminUsage = "usage: egresslab-helper vault-init | vault-check | vault-inventory | vault-stage PROFILE_ID |" +
	" vault-revoke PROFILE_ID [ROLE=STAGE_ID ...]"

// expectedStages parses vault-stage PROFILE_ID and vault-revoke PROFILE_ID [ROLE=STAGE_ID ...]. With
// stages given, every one must parse: a revoke never falls back to the unchecked form.
func expectedStages(args []string) ([]agent.WireGuardStageReference, bool) {
	if len(args) < 2 || !helperauth.ValidProfileID(args[1]) {
		return nil, false
	}

	if args[0] == "vault-stage" {
		return nil, len(args) == 2
	}

	if args[0] != "vault-revoke" {
		return nil, false
	}

	expected := make([]agent.WireGuardStageReference, 0, len(args)-2)
	for _, arg := range args[2:] {
		role, stageID, ok := strings.Cut(arg, "=")
		if !ok || !helperauth.ValidStageID(stageID) ||
			(role != agent.StageInventoryLegacyRole && !helperauth.ValidRouteStageRole(role)) {
			return nil, false
		}
		expected = append(expected, agent.WireGuardStageReference{ProfileID: args[1], Role: role, StageID: stageID})
	}

	return expected, true
}

type vaultInventoryReport struct {
	Stages       []agent.WireGuardStageReference `json:"stages"`
	NetworkReady bool                            `json:"network_ready"`
}

// inventory prints stage identifiers only. A profile missing from one controller's data folder does
// not make its stage an orphan: another controller context may own it.
func (l vaultLayout) inventory(stdout io.Writer) error {
	vault, err := l.open()
	if err != nil {
		return err
	}
	defer vault.Close()

	stages, err := vault.Inventory()
	if err != nil {
		return err
	}

	return json.NewEncoder(stdout).Encode(vaultInventoryReport{Stages: stages})
}

// The vault commands are never reachable through the helper socket.
func runVaultAdmin(args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("vault administration requires root")
	}

	return managedLayout.admin(args, os.Stdout)
}

func (l vaultLayout) admin(args []string, stdout io.Writer) error {
	if len(args) == 1 && args[0] == "vault-init" {
		if err := l.initialize(); err != nil {
			return err
		}

		_, err := fmt.Fprintln(stdout, "Managed WireGuard vault initialized")
		return err
	}

	if len(args) == 1 && args[0] == "vault-check" {
		return l.check(stdout)
	}

	if len(args) == 1 && args[0] == "vault-inventory" {
		return l.inventory(stdout)
	}

	expected, ok := expectedStages(args)
	if !ok {
		return errors.New(vaultAdminUsage)
	}

	vault, err := l.open()
	if err != nil {
		return err
	}
	defer vault.Close()

	profileID := args[1]

	if args[0] == "vault-revoke" {
		if len(expected) == 0 {
			return vault.Revoke(profileID)
		}
		return vault.RevokeChecked(profileID, expected)
	}

	exists, err := l.fileExists(l.importPath())
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%s is missing", l.importPath())
	}

	// Importer errors name a line and a cause, never config content. An incompatible file is refused
	// before it is saved, and stays in the import slot.
	if _, err := vault.StageManagedFile(profileID, l.importPath()); err != nil {
		return fmt.Errorf("WireGuard config staging failed: %w", err)
	}

	// The plaintext copy is consumed; the vault keeps only the encrypted config.
	if err := os.Remove(l.importPath()); err != nil {
		return fmt.Errorf("staged, but could not remove %s: %w", l.importPath(), err)
	}

	info, err := vault.readStage(profileID)
	if err != nil {
		return err
	}

	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")

	return encoder.Encode(info)
}
