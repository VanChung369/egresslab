package control

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"
)

func (s *Store) CreateEndpoint(name, protocol, profileID string, port int) (ProxyEndpoint, error) {
	return s.createEndpoint(name, protocol, profileID, port, false, nil)
}

// prepareCredentials runs after validation, before the new ID becomes visible to a listener.
func (s *Store) createEndpoint(name, protocol, profileID string, port int, noAuthentication bool, prepareCredentials func(string) error) (ProxyEndpoint, error) {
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

	endpoint := ProxyEndpoint{
		ID:               newID("proxy"),
		Name:             name,
		Protocol:         protocol,
		ListenHost:       EndpointListenHost,
		NoAuthentication: noAuthentication,
		Port:             port,
		ProfileID:        profileID,
		Status:           EndpointDraft,
		CreatedAt:        time.Now().UTC(),
	}

	validate := func() error {
		if !slices.ContainsFunc(s.profiles, func(p RoutingProfile) bool { return p.ID == profileID }) {
			return fmt.Errorf("%w: select a valid routing profile", ErrValidation)
		}

		for _, p := range s.proxies {
			if p.Port == port {
				return fmt.Errorf("%w: local port already assigned", ErrConflict)
			}

			if nameKey(p.Name) == nameKey(name) {
				return fmt.Errorf("%w: endpoint name already exists", ErrConflict)
			}
		}

		return nil
	}

	if prepareCredentials != nil {
		if err := s.Reload(); err != nil {
			return ProxyEndpoint{}, err
		}
		s.mu.RLock()
		err := validate()
		s.mu.RUnlock()
		if err != nil {
			return ProxyEndpoint{}, err
		}

		if err := prepareCredentials(endpoint.ID); err != nil {
			removeEndpointCredentials(filepath.Dir(s.path), endpoint.ID)
			return ProxyEndpoint{}, err
		}
	}

	err = s.mutate(func() error {
		if err := validate(); err != nil {
			return err
		}
		s.proxies = append(s.proxies, endpoint)
		return nil
	})
	if prepareCredentials != nil && err != nil && !errors.Is(err, ErrUnsynced) {
		removeEndpointCredentials(filepath.Dir(s.path), endpoint.ID)
	}

	return visibleResult(endpoint, err)
}

// UpdateEndpointPort keeps the endpoint ID and credentials. The serving lock excludes listeners
// started by either the desktop or the lab CLI.
func (s *Store) UpdateEndpointPort(id string, port int) (ProxyEndpoint, error) {
	if !ValidEndpointID(id) {
		return ProxyEndpoint{}, ErrNotFound
	}
	if port < MinProxyPort || port > MaxProxyPort {
		return ProxyEndpoint{}, fmt.Errorf("%w: port must be %d-%d", ErrValidation, MinProxyPort, MaxProxyPort)
	}
	root := filepath.Dir(s.path)
	if err := requireStoredEndpoint(root, id); err != nil {
		return ProxyEndpoint{}, err
	}
	serving, err := lockEndpointServing(root, id)
	if err != nil {
		return ProxyEndpoint{}, err
	}
	defer serving.Close()

	var updated ProxyEndpoint
	err = s.mutate(func() error {
		index := slices.IndexFunc(s.proxies, func(endpoint ProxyEndpoint) bool { return endpoint.ID == id })
		if index < 0 {
			return ErrNotFound
		}
		if slices.ContainsFunc(s.proxies, func(endpoint ProxyEndpoint) bool {
			return endpoint.ID != id && endpoint.Port == port
		}) {
			return fmt.Errorf("%w: local port already assigned", ErrConflict)
		}
		s.proxies[index].Port = port
		updated = s.proxies[index]
		return nil
	})
	return visibleResult(updated, err)
}

// DeleteEndpoint is refused while any process serves the endpoint: its listener keeps the port and the
// credentials it checks. The serving lock is taken before the store's own, and held through the
// best-effort nonce removal that follows a confirmed save.
func (s *Store) DeleteEndpoint(id string) error {
	if !ValidEndpointID(id) {
		return ErrNotFound
	}

	// Checked against the file, not the served state, before a serving lock is made for the ID.
	if err := s.Reload(); err != nil {
		return err
	}

	s.mu.RLock()
	known := slices.ContainsFunc(s.proxies, func(endpoint ProxyEndpoint) bool { return endpoint.ID == id })
	s.mu.RUnlock()

	if !known {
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

	err = s.mutate(func() error {
		index := slices.IndexFunc(s.proxies, func(endpoint ProxyEndpoint) bool { return endpoint.ID == id })
		if index < 0 {
			return ErrNotFound
		}

		s.proxies = slices.Delete(s.proxies, index, index+1)

		return nil
	})

	// Kept on ErrUnsynced: a crash could bring the endpoint back, and its credentials must still work.
	if err == nil {
		removeEndpointCredentials(filepath.Dir(s.path), id)
	}

	return err
}
