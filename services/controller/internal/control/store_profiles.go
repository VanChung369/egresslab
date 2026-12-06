package control

import (
	"fmt"
	"slices"
	"time"
)

type profileSettings struct {
	Name               string          `json:"name"`
	Route              RouteDefinition `json:"route"`
	PreferredRuntimeID *string         `json:"preferred_runtime_id"`
}

func (settings profileSettings) validate() (string, RouteDefinition, error) {
	name, err := validateName(settings.Name)
	if err != nil {
		return "", RouteDefinition{}, err
	}
	if id := settings.PreferredRuntimeID; id != nil && *id != "" && !ValidRuntimeID(*id) {
		return "", RouteDefinition{}, fmt.Errorf("%w: invalid preferred runtime id", ErrValidation)
	}
	route, err := canonicalRoute(settings.Route)
	return name, route, err
}

func (s *Store) CreateProfile(name string) (RoutingProfile, error) {
	return s.CreateProfileWithRoute(name, RouteDefinition{})
}

func (s *Store) CreateProfileWithRoute(name string, route RouteDefinition) (RoutingProfile, error) {
	return s.createProfile(profileSettings{Name: name, Route: route})
}

func (s *Store) createProfile(settings profileSettings) (RoutingProfile, error) {
	name, route, err := settings.validate()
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
	if settings.PreferredRuntimeID != nil {
		profile.PreferredRuntimeID = *settings.PreferredRuntimeID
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
	return s.configureProfile(id, profileSettings{Name: name})
}

// The desktop handler holds the unbound-profile guard for routing changes.
func (s *Store) configureProfile(id string, settings profileSettings) (RoutingProfile, error) {
	name, route, err := settings.validate()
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

		p := &s.profiles[index]
		p.Name = name
		if settings.Route != (RouteDefinition{}) {
			p.Route = route
		}
		if settings.PreferredRuntimeID != nil {
			p.PreferredRuntimeID = *settings.PreferredRuntimeID
		}
		renamed = *p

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
