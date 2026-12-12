package control

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	ErrNotFound   = errors.New("resource not found")
	ErrConflict   = errors.New("resource conflict")
	ErrValidation = errors.New("invalid resource")
)

// This is configuration state, not a claim that network resources are active.
type RoutingProfile struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	TunnelID           string          `json:"tunnel_id,omitempty"`
	Status             string          `json:"status"`
	UniqueIPRequired   bool            `json:"unique_ip_required"`
	KillSwitchRequired bool            `json:"kill_switch_required"`
	Route              RouteDefinition `json:"route,omitzero"`
	PreferredRuntimeID string          `json:"preferred_runtime_id,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
}

const (
	ProxyProtocolSOCKS5      = "socks5"
	ProxyProtocolHTTPConnect = "http-connect"

	// EndpointListenHost is the only address an endpoint listens on: nothing is served to the LAN.
	EndpointListenHost = "127.0.0.1"

	// EndpointDraft is a stored endpoint's only status; whether it is served is the controller's.
	EndpointDraft = "draft"

	// ProfileUnconfigured is a stored profile's only status; its route is read from the runtime.
	ProfileUnconfigured = "unconfigured"

	MinProxyPort = 1024
	MaxProxyPort = 65535

	minNameRunes = 2
	maxNameRunes = 64
)

func ValidProxyProtocol(protocol string) bool {
	return protocol == ProxyProtocolSOCKS5 || protocol == ProxyProtocolHTTPConnect
}

type ProxyEndpoint struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Protocol         string    `json:"protocol"`
	NoAuthentication bool      `json:"no_authentication,omitempty"`
	ListenHost       string    `json:"listen_host"`
	Port             int       `json:"port"`
	ProfileID        string    `json:"profile_id"`
	Status           string    `json:"status"`
	CreatedAt        time.Time `json:"created_at"`
}

type snapshot struct {
	Version   int              `json:"version"`
	Profiles  []RoutingProfile `json:"profiles"`
	Endpoints []ProxyEndpoint  `json:"endpoints"`
}

// Store serves reads from the state last loaded or saved; every write reloads the file first.
type Store struct {
	mu       sync.RWMutex
	path     string
	profiles []RoutingProfile
	proxies  []ProxyEndpoint
}

func NewStore(path string) (*Store, error) {
	profiles, proxies, err := loadState(path)
	if err != nil {
		return nil, err
	}

	return &Store{path: path, profiles: profiles, proxies: proxies}, nil
}

// loadState reads and validates the state file; a missing file is an empty state.
func loadState(path string) ([]RoutingProfile, []ProxyEndpoint, error) {
	profiles, proxies := []RoutingProfile{}, []ProxyEndpoint{}

	data, err := readStateFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return profiles, proxies, nil
	}
	if err != nil {
		return nil, nil, err
	}

	state, err := decodeState(path, data)
	if err != nil {
		return nil, nil, err
	}

	if state.Profiles != nil {
		profiles = state.Profiles
	}

	if state.Endpoints != nil {
		proxies = state.Endpoints
	}

	return profiles, proxies, nil
}

// decodeState is the one reader of a state file's contents: every check a load makes is here.
func decodeState(path string, data []byte) (snapshot, error) {
	var state snapshot
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&state); err != nil {
		return snapshot{}, fmt.Errorf("read state: %w", err)
	}

	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return snapshot{}, fmt.Errorf("read state: %w: trailing data after the state object", ErrInvalidState)
	}

	if err := RejectRepeatedKeys(data); err != nil {
		return snapshot{}, fmt.Errorf("read state: %w: %v", ErrInvalidState, err)
	}

	if err := rejectNull(data); err != nil {
		return snapshot{}, fmt.Errorf("read state: %w: %v", ErrInvalidState, err)
	}

	if state.Version != 1 && state.Version != routedStateVersion {
		return snapshot{}, fmt.Errorf("unsupported state version %d", state.Version)
	}

	if err := validateSnapshot(state); err != nil {
		return snapshot{}, fmt.Errorf("read state %s: %w", path, err)
	}

	return state, nil
}

// mutate applies change to the state as the file holds it when the write starts, so an edit saved
// before then is kept (an invalid one refuses the write), and saves the result. A refused change, or a
// save that failed before the file was replaced, leaves the store as the file was read; after the
// replace the store keeps the change even if the directory sync fails (ErrUnsynced).
func (s *Store) mutate(change func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	profiles, proxies, err := loadState(s.path)
	if err != nil {
		return err
	}

	s.profiles, s.proxies = slices.Clone(profiles), slices.Clone(proxies)

	err = change()
	if err == nil {
		err = s.saveLocked()
	}

	if err != nil && !errors.Is(err, ErrUnsynced) {
		s.profiles, s.proxies = profiles, proxies
	}

	return err
}

// visibleResult returns value when its change is in the file (saved, or ErrUnsynced), else the zero value.
func visibleResult[T any](value T, err error) (T, error) {
	if err != nil && !errors.Is(err, ErrUnsynced) {
		var zero T
		return zero, err
	}

	return value, err
}

// Reload replaces the served state with the file's, for a decision that must see edits made since the
// last load or save. On an error the served state stays.
func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	profiles, proxies, err := loadState(s.path)
	if err != nil {
		return err
	}

	s.profiles, s.proxies = profiles, proxies

	return nil
}

func newID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}

	return prefix + "_" + hex.EncodeToString(b[:])
}

// nameKey is the one comparison for duplicate names, when stored and when loaded: EqualFold and
// ToLower disagree on some letters (I and İ), and a pair stored under one would fail the other.
func nameKey(name string) string { return strings.ToLower(name) }

func validateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) < minNameRunes || utf8.RuneCountInString(name) > maxNameRunes {
		return "", fmt.Errorf("%w: name must be %d-%d characters", ErrValidation, minNameRunes, maxNameRunes)
	}

	return name, nil
}

// Snapshot returns profiles and endpoints from one state, for a decision that reads both.
func (s *Store) Snapshot() ([]RoutingProfile, []ProxyEndpoint) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return slices.Clone(s.profiles), slices.Clone(s.proxies)
}

func (s *Store) Profiles() []RoutingProfile {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return append([]RoutingProfile{}, s.profiles...)
}

func (s *Store) Endpoints() []ProxyEndpoint {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return append([]ProxyEndpoint{}, s.proxies...)
}
