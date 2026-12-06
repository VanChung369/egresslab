package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	TopologySingleHop = "single_hop"
	TopologyDoubleHop = "double_hop"
	TransportDirect   = "direct"
)

// RouteDefinition is configuration: the route a connect would build, not one that exists
// (docs/ROUTE-TOPOLOGY.md). The zero value is a single hop over direct WireGuard, the only form a
// profile without one, stored before routes existed, can mean; that default is therefore stored as
// the zero value and never spelled out.
type RouteDefinition struct {
	Topology  string `json:"topology"`
	Transport string `json:"transport"`
	// The provider chains servers behind its one config: EgressLab verifies the exit only.
	ProviderMultiHop bool `json:"provider_multi_hop,omitempty"`
}

// UnmarshalJSON takes a route only as a whole object. null, {}, empty strings or a repeated key
// would otherwise read as the default or as one of two values, and a reader from before routes
// refuses any route key. Values are checked later, by canonicalRoute or validateStoredRoute.
func (r *RouteDefinition) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))

	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return errors.New("route must be an object")
	}

	var route RouteDefinition

	seen := map[string]bool{}

	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}

		key, _ := token.(string)
		if seen[key] {
			return fmt.Errorf("route field %q repeated", key)
		}
		seen[key] = true

		var into any

		switch key {
		case "topology":
			into = &route.Topology
		case "transport":
			into = &route.Transport
		case "provider_multi_hop":
			into = &route.ProviderMultiHop
		default:
			return fmt.Errorf("unknown route field %q", key)
		}

		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return err
		}

		if string(raw) == "null" {
			return fmt.Errorf("route field %q is null", key)
		}

		if err := json.Unmarshal(raw, into); err != nil {
			return fmt.Errorf("route field %q: %w", key, err)
		}
	}

	if route.Topology == "" || route.Transport == "" {
		return errors.New("route needs a topology and a transport")
	}

	*r = route

	return nil
}

// canonicalRoute validates r and returns its stored form.
func canonicalRoute(r RouteDefinition) (RouteDefinition, error) {
	if r == (RouteDefinition{}) {
		return r, nil
	}

	if err := r.validate(); err != nil {
		return RouteDefinition{}, err
	}

	if r == (RouteDefinition{Topology: TopologySingleHop, Transport: TransportDirect}) {
		return RouteDefinition{}, nil
	}

	return r, nil
}

func (r RouteDefinition) validate() error {
	switch r.Topology {
	case TopologySingleHop, TopologyDoubleHop:
	default:
		return fmt.Errorf("%w: topology must be %s or %s", ErrValidation, TopologySingleHop, TopologyDoubleHop)
	}

	if r.Transport != TransportDirect {
		return fmt.Errorf("%w: transport must be %s", ErrValidation, TransportDirect)
	}

	if r.ProviderMultiHop && r.Topology != TopologySingleHop {
		return fmt.Errorf("%w: a provider's multi-hop server is one config, a single hop", ErrValidation)
	}

	return nil
}

// validateStoredRoute accepts only a route exactly as canonicalRoute would have stored it.
func validateStoredRoute(r RouteDefinition) error {
	stored, err := canonicalRoute(r)
	if err != nil {
		return err
	}

	if stored != r {
		return errors.New("default route spelled out")
	}

	return nil
}

// SingleHop reports whether the profile asks for the only route the helper builds today. Nothing is
// signed to build a route for any other: that would connect another route than the profile names.
func (p RoutingProfile) SingleHop() bool {
	return p.Route == (RouteDefinition{}) ||
		(p.Route.Topology == TopologySingleHop && p.Route.Transport == TransportDirect)
}

// Topology is the one the profile asks for; a profile without a route asks for a single hop.
func (p RoutingProfile) Topology() string {
	if p.Route == (RouteDefinition{}) {
		return TopologySingleHop
	}

	return p.Route.Topology
}
