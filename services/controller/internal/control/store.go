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
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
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
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Protocol   string    `json:"protocol"`
	ListenHost string    `json:"listen_host"`
	Port       int       `json:"port"`
	ProfileID  string    `json:"profile_id"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
}

type snapshot struct {
	Version   int              `json:"version"`
	Profiles  []RoutingProfile `json:"profiles"`
	Endpoints []ProxyEndpoint  `json:"endpoints"`
}

type Store struct {
	mu       sync.RWMutex
	path     string
	profiles []RoutingProfile
	proxies  []ProxyEndpoint
}

func NewStore(path string) (*Store, error) {
	s := &Store{
		path:     path,
		profiles: []RoutingProfile{},
		proxies:  []ProxyEndpoint{},
	}

	data, err := readStateFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}

	var state snapshot
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&state); err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}

	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read state: %w: trailing data after the state object", ErrInvalidState)
	}

	if err := rejectRepeatedKeys(data); err != nil {
		return nil, fmt.Errorf("read state: %w: %v", ErrInvalidState, err)
	}

	if state.Version != 1 && state.Version != routedStateVersion {
		return nil, fmt.Errorf("unsupported state version %d", state.Version)
	}

	if err := validateSnapshot(state); err != nil {
		return nil, fmt.Errorf("read state %s: %w", path, err)
	}

	if state.Profiles != nil {
		s.profiles = state.Profiles
	}

	if state.Endpoints != nil {
		s.proxies = state.Endpoints
	}

	return s, nil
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

func (s *Store) CreateProfile(name string) (RoutingProfile, error) {
	return s.CreateProfileWithRoute(name, RouteDefinition{})
}

func (s *Store) CreateProfileWithRoute(name string, route RouteDefinition) (RoutingProfile, error) {
	name, err := validateName(name)
	if err != nil {
		return RoutingProfile{}, err
	}

	route, err = canonicalRoute(route)
	if err != nil {
		return RoutingProfile{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, p := range s.profiles {
		if nameKey(p.Name) == nameKey(name) {
			return RoutingProfile{}, fmt.Errorf("%w: profile name already exists", ErrConflict)
		}
	}

	profile := RoutingProfile{
		ID:                 newID("profile"),
		Name:               name,
		Status:             ProfileUnconfigured,
		UniqueIPRequired:   true,
		KillSwitchRequired: true,
		Route:              route,
		CreatedAt:          time.Now().UTC(),
	}

	s.profiles = append(s.profiles, profile)

	if err := s.saveLocked(); err != nil {
		s.profiles = s.profiles[:len(s.profiles)-1]
		return RoutingProfile{}, err
	}

	return profile, nil
}

// RenameProfile changes the name only: the ID, which bindings, stages and holds name, stays.
func (s *Store) RenameProfile(id, name string) (RoutingProfile, error) {
	name, err := validateName(name)
	if err != nil {
		return RoutingProfile{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	index := slices.IndexFunc(s.profiles, func(p RoutingProfile) bool { return p.ID == id })
	if index < 0 {
		return RoutingProfile{}, ErrNotFound
	}

	for i, p := range s.profiles {
		if i != index && nameKey(p.Name) == nameKey(name) {
			return RoutingProfile{}, fmt.Errorf("%w: profile name already exists", ErrConflict)
		}
	}

	previous := s.profiles[index]
	s.profiles[index].Name = name

	if err := s.saveLocked(); err != nil {
		s.profiles[index] = previous
		return RoutingProfile{}, err
	}

	return s.profiles[index], nil
}

func (s *Store) CreateEndpoint(name, protocol, profileID string, port int) (ProxyEndpoint, error) {
	name, err := validateName(name)
	if err != nil {
		return ProxyEndpoint{}, err
	}

	if !ValidProxyProtocol(protocol) {
		return ProxyEndpoint{}, fmt.Errorf("%w: protocol must be %s or %s", ErrValidation, ProxyProtocolSOCKS5,
			ProxyProtocolHTTPConnect)
	}

	if port < MinProxyPort || port > MaxProxyPort {
		return ProxyEndpoint{}, fmt.Errorf("%w: port must be %d-%d", ErrValidation, MinProxyPort, MaxProxyPort)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	found := false
	for _, p := range s.profiles {
		if p.ID == profileID {
			found = true
			break
		}
	}

	if !found {
		return ProxyEndpoint{}, fmt.Errorf("%w: select a valid routing profile", ErrValidation)
	}

	for _, p := range s.proxies {
		if p.Port == port {
			return ProxyEndpoint{}, fmt.Errorf("%w: local port already assigned", ErrConflict)
		}

		if nameKey(p.Name) == nameKey(name) {
			return ProxyEndpoint{}, fmt.Errorf("%w: endpoint name already exists", ErrConflict)
		}
	}

	endpoint := ProxyEndpoint{
		ID:         newID("proxy"),
		Name:       name,
		Protocol:   protocol,
		ListenHost: EndpointListenHost,
		Port:       port,
		ProfileID:  profileID,
		Status:     EndpointDraft,
		CreatedAt:  time.Now().UTC(),
	}

	s.proxies = append(s.proxies, endpoint)

	if err := s.saveLocked(); err != nil {
		s.proxies = s.proxies[:len(s.proxies)-1]
		return ProxyEndpoint{}, err
	}

	return endpoint, nil
}

// DeleteEndpoint is refused while any process serves the endpoint: its listener keeps the port and the
// credentials it checks. The serving lock is taken before the store's own, and held until the nonce is gone.
func (s *Store) DeleteEndpoint(id string) error {
	s.mu.RLock()
	known := slices.ContainsFunc(s.proxies, func(endpoint ProxyEndpoint) bool { return endpoint.ID == id })
	s.mu.RUnlock()

	if !known || !ValidEndpointID(id) {
		return ErrNotFound
	}

	serving, err := lockEndpointServing(filepath.Dir(s.path), id)
	if errors.Is(err, ErrEndpointServed) {
		return fmt.Errorf("%w: %w", ErrConflict, ErrEndpointServed)
	}

	if err != nil {
		return err
	}
	defer serving.Close()

	s.mu.Lock()
	defer s.mu.Unlock()

	for i, endpoint := range s.proxies {
		if endpoint.ID != id {
			continue
		}

		s.proxies = append(s.proxies[:i], s.proxies[i+1:]...)

		if err := s.saveLocked(); err != nil {
			s.proxies = append(s.proxies[:i], append([]ProxyEndpoint{endpoint}, s.proxies[i:]...)...)
			return err
		}

		removeEndpointCredentials(filepath.Dir(s.path), id)

		return nil
	}

	return ErrNotFound
}

func (s *Store) DeleteProfile(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, endpoint := range s.proxies {
		if endpoint.ProfileID == id {
			return fmt.Errorf("%w: profile has attached proxy endpoints", ErrConflict)
		}
	}

	for i, profile := range s.profiles {
		if profile.ID != id {
			continue
		}

		s.profiles = append(s.profiles[:i], s.profiles[i+1:]...)

		if err := s.saveLocked(); err != nil {
			s.profiles = append(s.profiles[:i], append([]RoutingProfile{profile}, s.profiles[i:]...)...)
			return err
		}

		return nil
	}

	return ErrNotFound
}

// routedStateVersion marks a state with a profile whose route is not the default. Without one the
// state stays version 1, byte for byte, and a controller from before routes still reads it; with one,
// such a controller refuses the version rather than drop the route.
const routedStateVersion = 2

func stateVersion(profiles []RoutingProfile) int {
	for _, p := range profiles {
		if p.Route != (RouteDefinition{}) {
			return routedStateVersion
		}
	}

	return 1
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}

	state := snapshot{
		Version:   stateVersion(s.profiles),
		Profiles:  s.profiles,
		Endpoints: s.proxies,
	}

	contents, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".egresslab-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	if err = tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}

	if _, err = tmp.Write(contents); err != nil {
		tmp.Close()
		return err
	}

	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}

	if err = tmp.Close(); err != nil {
		return err
	}

	if err = replaceStateFile(tmp.Name(), s.path); err != nil {
		return err
	}

	return syncDir(filepath.Dir(s.path))
}

// syncDir makes a rename in dir survive a crash. Windows has no directory fsync, and a filesystem
// that cannot sync a directory is left as it is.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}

	d, err := os.Open(dir)
	if err != nil {
		return err
	}

	err = d.Sync()
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		err = nil
	}

	return errors.Join(err, d.Close())
}
