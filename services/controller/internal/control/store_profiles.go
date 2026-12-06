package control

import (
	"fmt"
	"slices"
	"time"
)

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

	profile := RoutingProfile{
		ID:                 newID("profile"),
		Name:               name,
		Status:             ProfileUnconfigured,
		UniqueIPRequired:   true,
		KillSwitchRequired: true,
		Route:              route,
		CreatedAt:          time.Now().UTC(),
	}

	err = s.mutate(func() error {
		if s.profileNamed(name, "") {
			return fmt.Errorf("%w: profile name already exists", ErrConflict)
		}

		s.profiles = append(s.profiles, profile)

		return nil
	})

	return visibleResult(profile, err)
}

// RenameProfile changes the name only: the ID, which bindings, stages and holds name, stays.
func (s *Store) RenameProfile(id, name string) (RoutingProfile, error) {
	name, err := validateName(name)
	if err != nil {
		return RoutingProfile{}, err
	}

	var renamed RoutingProfile

	err = s.mutate(func() error {
		index := slices.IndexFunc(s.profiles, func(p RoutingProfile) bool { return p.ID == id })
		if index < 0 {
			return ErrNotFound
		}

		if s.profileNamed(name, id) {
			return fmt.Errorf("%w: profile name already exists", ErrConflict)
		}

		s.profiles[index].Name = name
		renamed = s.profiles[index]

		return nil
	})

	return visibleResult(renamed, err)
}

func (s *Store) DeleteProfile(id string) error {
	return s.mutate(func() error {
		if slices.ContainsFunc(s.proxies, func(e ProxyEndpoint) bool { return e.ProfileID == id }) {
			return fmt.Errorf("%w: profile has attached proxy endpoints", ErrConflict)
		}

		index := slices.IndexFunc(s.profiles, func(p RoutingProfile) bool { return p.ID == id })
		if index < 0 {
			return ErrNotFound
		}

		s.profiles = slices.Delete(s.profiles, index, index+1)

		return nil
	})
}

// profileNamed reports another profile than except with this name.
func (s *Store) profileNamed(name, except string) bool {
	return slices.ContainsFunc(s.profiles, func(p RoutingProfile) bool {
		return p.ID != except && nameKey(p.Name) == nameKey(name)
	})
}
