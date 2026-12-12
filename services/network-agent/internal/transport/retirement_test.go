package transport

import (
	"context"
	"errors"
	"strings"
	"testing"
)

var (
	relayConfig      = Config{Kind: KindRelay, Adapter: AdapterWSTunnel}
	otherRelayConfig = Config{Kind: KindRelay, Adapter: "test-relay"}
)

// relayRegistry resolves two fake relay adapters for every role; neither is a production adapter.
func relayRegistry() *Registry {
	fake := func(id AdapterID) Adapter {
		return fakeAdapter{descriptor: Descriptor{ID: id, Kind: KindRelay, SingleHop: true, EntryHop: true, ExitHop: true, ManagedResources: true}}
	}
	return NewRegistry(fake(AdapterWSTunnel), fake(otherRelayConfig.Adapter))
}

func bind(t *testing.T, cfg Config, owner Owner) Binding {
	t.Helper()
	binding, err := relayRegistry().Bind(cfg, owner)
	if err != nil {
		t.Fatal(err)
	}
	return binding
}

// hopFake is a relay hop's transport whose resources end up in state managed once stopped.
func hopFake(t *testing.T, role HopRole, managed ResourceState) (*lifecycleFake, RouteTransport) {
	t.Helper()
	return boundFake(t, role, relayConfig, managed)
}

// boundFake is hopFake bound to cfg.
func boundFake(t *testing.T, role HopRole, cfg Config, managed ResourceState) (*lifecycleFake, RouteTransport) {
	t.Helper()
	owner := testOwner()
	owner.Role = role
	fake := &lifecycleFake{binding: bind(t, cfg, owner), state: ResourcesPresent, keepResources: managed != ResourcesAbsent}
	if managed == ResourcesUnknown {
		fake.state = ResourcesUnknown
	}
	return fake, RouteTransport{Instance: fake, Owner: owner}
}

// Only WireGuard and the managed transport both Absent let a route retire; its transport is not even
// stopped before WireGuard is proven gone.
func TestRetireRouteStates(t *testing.T) {
	plan := RoutePlan{Topology: TopologySingleHop, Entry: relayConfig}
	states := map[string]ResourceState{"Absent": ResourcesAbsent, "Present": ResourcesPresent, "Unknown": ResourcesUnknown}
	for wgName, wireGuard := range states {
		for managedName, managed := range states {
			t.Run("WireGuard "+wgName+", managed "+managedName, func(t *testing.T) {
				fake, hop := hopFake(t, RoleSingle, managed)
				err := RetireRoute(context.Background(), plan, wireGuard, map[HopRole]RouteTransport{RoleSingle: hop})
				switch {
				case wireGuard == ResourcesAbsent && managed == ResourcesAbsent:
					if err != nil || fake.stopCalls != 1 {
						t.Fatalf("retire: %v, %d stops", err, fake.stopCalls)
					}
				case !errors.Is(err, ErrTransportRetirementUnconfirmed):
					t.Fatalf("retired: %v", err)
				case wireGuard != ResourcesAbsent && fake.stopCalls != 0:
					t.Fatal("transport stopped before WireGuard was proven gone")
				}
			})
		}
	}
}

func TestRetireRouteRefusals(t *testing.T) {
	double := RoutePlan{Topology: TopologyDoubleHop, Entry: relayConfig, Exit: DirectConfig()}
	for name, tc := range map[string]struct {
		plan  RoutePlan
		hops  func(t *testing.T) map[HopRole]RouteTransport
		ctxOK bool
	}{
		"relay hop without its transport": {double, noHops, true},
		"nil instance":                    {double, withHop(RoleEntry, func(h *RouteTransport) { h.Instance = nil }), true},
		"transport under the other role":  {double, withHop(RoleExit, nil), true},
		"the other hop's transport": {double, func(t *testing.T) map[HopRole]RouteTransport {
			_, hop := hopFake(t, RoleExit, ResourcesAbsent)
			return map[HopRole]RouteTransport{RoleEntry: hop}
		}, true},
		"owner of another role":              {double, withHop(RoleEntry, func(h *RouteTransport) { h.Owner.Role = RoleExit }), true},
		"another profile":                    {double, withHop(RoleEntry, func(h *RouteTransport) { h.Owner.ProfileID = testProfilePrefix + strings.Repeat("f", 16) }), true},
		"another generation":                 {double, withHop(RoleEntry, func(h *RouteTransport) { h.Owner.Generation = otherGeneration() }), true},
		"stop failed":                        {double, withFake(RoleEntry, func(f *lifecycleFake) { f.stopErr = errors.New(lifecycleSecret) }), true},
		"inspect failed":                     {double, withFake(RoleEntry, func(f *lifecycleFake) { f.inspectErr = errors.New(lifecycleSecret) }), true},
		"canceled context":                   {double, withHop(RoleEntry, nil), false},
		"transport of a direct hop":          {DirectDoubleHopPlan(), withHop(RoleEntry, nil), true},
		"no topology":                        {RoutePlan{Entry: relayConfig}, withHop(RoleSingle, nil), true},
		"single hop with an exit":            {RoutePlan{Topology: TopologySingleHop, Entry: relayConfig, Exit: DirectConfig()}, withHop(RoleSingle, nil), true},
		"relay without an adapter":           {RoutePlan{Topology: TopologySingleHop, Entry: Config{Kind: KindRelay}}, withHop(RoleSingle, nil), true},
		"exit config missing":                {RoutePlan{Topology: TopologyDoubleHop, Entry: relayConfig}, withHop(RoleEntry, nil), true},
		"no plan, no transports":             {RoutePlan{}, noHops, true},
		"bound to a direct config":           {RoutePlan{Topology: TopologySingleHop, Entry: relayConfig}, withConfig(RoleSingle, DirectConfig()), true},
		"bound to another adapter":           {RoutePlan{Topology: TopologySingleHop, Entry: relayConfig}, withConfig(RoleSingle, otherRelayConfig), true},
		"plan of another adapter":            {RoutePlan{Topology: TopologySingleHop, Entry: otherRelayConfig}, withHop(RoleSingle, nil), true},
		"invalid direct plan, no transports": {RoutePlan{Topology: TopologySingleHop, Entry: DirectConfig(), Exit: DirectConfig()}, noHops, true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			if !tc.ctxOK {
				cancel()
			}
			defer cancel()
			if err := RetireRoute(ctx, tc.plan, ResourcesAbsent, tc.hops(t)); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
				t.Fatalf("retired: %v", err)
			}
		})
	}
}

func noHops(*testing.T) map[HopRole]RouteTransport { return nil }

func withHop(role HopRole, change func(*RouteTransport)) func(*testing.T) map[HopRole]RouteTransport {
	return func(t *testing.T) map[HopRole]RouteTransport {
		_, hop := hopFake(t, role, ResourcesAbsent)
		if change != nil {
			change(&hop)
		}
		return map[HopRole]RouteTransport{role: hop}
	}
}

func withConfig(role HopRole, cfg Config) func(*testing.T) map[HopRole]RouteTransport {
	return func(t *testing.T) map[HopRole]RouteTransport {
		_, hop := boundFake(t, role, cfg, ResourcesAbsent)
		return map[HopRole]RouteTransport{role: hop}
	}
}

func withFake(role HopRole, change func(*lifecycleFake)) func(*testing.T) map[HopRole]RouteTransport {
	return func(t *testing.T) map[HopRole]RouteTransport {
		fake, hop := hopFake(t, role, ResourcesAbsent)
		change(fake)
		return map[HopRole]RouteTransport{role: hop}
	}
}

// Every transport is checked against its hop before any is stopped: a valid entry is left running when
// the exit's transport does not match.
func TestRetireRouteChecksEveryHopFirst(t *testing.T) {
	plan := RoutePlan{Topology: TopologyDoubleHop, Entry: relayConfig, Exit: relayConfig}
	profile := func(h *RouteTransport) { h.Owner.ProfileID = testProfilePrefix + strings.Repeat("f", 16) }
	lab := func(h *RouteTransport) { h.Owner.LabNamespace = testLabPrefix + strings.Repeat("f", 16) }
	generation := func(h *RouteTransport) { h.Owner.Generation = otherGeneration() }
	for name, tc := range map[string]struct {
		config Config
		change func(*RouteTransport)
		bound  func(*RouteTransport)
		want   error
	}{
		"bound to a direct config":      {DirectConfig(), nil, nil, ErrOwnershipMismatch},
		"bound to another adapter":      {otherRelayConfig, nil, nil, ErrOwnershipMismatch},
		"another profile":               {relayConfig, profile, nil, ErrOwnershipMismatch},
		"bound to another profile":      {relayConfig, profile, profile, ErrOwnershipMismatch},
		"binding of another profile":    {relayConfig, nil, profile, ErrOwnershipMismatch},
		"another lab":                   {relayConfig, lab, nil, ErrOwnershipMismatch},
		"bound to another lab":          {relayConfig, lab, lab, ErrOwnershipMismatch},
		"another generation":            {relayConfig, generation, nil, ErrOwnershipMismatch},
		"bound to another generation":   {relayConfig, generation, generation, ErrOwnershipMismatch},
		"binding of another generation": {relayConfig, nil, generation, ErrOwnershipMismatch},
		"under another role":            {relayConfig, func(h *RouteTransport) { h.Owner.Role = RoleSingle }, nil, ErrInvalidOwner},
		"nil instance":                  {relayConfig, func(h *RouteTransport) { h.Instance = nil }, nil, ErrInvalidOwner},
	} {
		t.Run(name, func(t *testing.T) {
			for _, bad := range []HopRole{RoleEntry, RoleExit} {
				fakes, hops := map[HopRole]*lifecycleFake{}, map[HopRole]RouteTransport{}
				for _, role := range []HopRole{RoleEntry, RoleExit} {
					fakes[role], hops[role] = hopFake(t, role, ResourcesAbsent)
				}
				fakes[bad], hops[bad] = boundFake(t, bad, tc.config, ResourcesAbsent)
				hop := hops[bad]
				if tc.change != nil {
					tc.change(&hop)
				}
				if tc.bound != nil {
					owner := hops[bad]
					tc.bound(&owner)
					fakes[bad].binding = bind(t, tc.config, owner.Owner)
				}
				hops[bad] = hop
				err := RetireRoute(context.Background(), plan, ResourcesAbsent, hops)
				if stops := fakes[RoleEntry].stopCalls + fakes[RoleExit].stopCalls; !errors.Is(err, ErrTransportRetirementUnconfirmed) || !errors.Is(err, tc.want) || stops != 0 {
					t.Fatalf("hop %s: %v, %d stops", bad, err, stops)
				}
			}
		})
	}
}

// Both relays of a double hop are retired, each under its own owner; one that keeps its resources holds
// the route, and the other is still retired.
func TestRetireRouteBothRelays(t *testing.T) {
	plan := RoutePlan{Topology: TopologyDoubleHop, Entry: relayConfig, Exit: relayConfig}
	for _, kept := range []ResourceState{ResourcesAbsent, ResourcesPresent} {
		entry, entryHop := hopFake(t, RoleEntry, ResourcesAbsent)
		exit, exitHop := hopFake(t, RoleExit, kept)
		err := RetireRoute(context.Background(), plan, ResourcesAbsent, map[HopRole]RouteTransport{RoleEntry: entryHop, RoleExit: exitHop})
		if (err == nil) != (kept == ResourcesAbsent) || entry.stopCalls != 1 || exit.stopCalls != 1 {
			t.Fatalf("exit %d: %v, stops %d %d", kept, err, entry.stopCalls, exit.stopCalls)
		}
	}
}

// A direct route has no managed transport: WireGuard alone decides, as before, whatever the context.
func TestRetireRouteDirect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, plan := range []RoutePlan{DirectSingleHopPlan(), DirectDoubleHopPlan()} {
		if err := RetireRoute(ctx, plan, ResourcesAbsent, nil); err != nil {
			t.Fatalf("%s: %v", plan.Topology, err)
		}
		for _, state := range []ResourceState{ResourcesPresent, ResourcesUnknown} {
			if err := RetireRoute(ctx, plan, state, nil); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
				t.Fatalf("%s with WireGuard %d: %v", plan.Topology, state, err)
			}
		}
	}
}
