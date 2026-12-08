package labops

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
	"github.com/VanChung369/egresslab/services/controller/internal/socks5"
)

// Defaults for a LAB_BUSY answer to the lease check: retried, never counted as a failure, but bounded.
const (
	DefaultLeaseBusyWait = 45 * time.Second
	DefaultLeaseBusyGap  = 250 * time.Millisecond
)

// EndpointRoute does not read the reservation journal.
type EndpointRoute struct {
	EndpointID      string
	Protocol        string
	Port            int
	ProfileID       string
	RuntimeID       string
	Namespace       string
	HelperEpoch     string
	Provider        string
	Target          string
	PublicKeySHA256 string
	DoubleHop       bool
}

// EndpointPlan authorizes nothing by itself.
type EndpointPlan struct {
	EndpointRoute
	ReservationID string
	Owner         control.LeaseOwner
	IPv4          string
}

func LookupEndpoint(dataDir, endpointID string) (control.ProxyEndpoint, error) {
	endpoint, _, err := lookupEndpoint(dataDir, endpointID)
	return endpoint, err
}

// lookupEndpoint reads the endpoint and its profile in one read of the store; the store refuses an
// endpoint whose profile it does not hold.
func lookupEndpoint(dataDir, endpointID string) (control.ProxyEndpoint, control.RoutingProfile, error) {
	if !control.ValidEndpointID(endpointID) {
		return control.ProxyEndpoint{}, control.RoutingProfile{}, control.ErrValidation
	}

	store, err := control.NewStore(filepath.Join(dataDir, "state.json"))
	if err != nil {
		return control.ProxyEndpoint{}, control.RoutingProfile{}, err
	}

	for _, item := range store.Endpoints() {
		if item.ID != endpointID {
			continue
		}

		for _, profile := range store.Profiles() {
			if profile.ID == item.ProfileID {
				return item, profile, nil
			}
		}
	}

	return control.ProxyEndpoint{}, control.RoutingProfile{}, control.ErrNotFound
}

// ReadEndpointRoute resolves a legacy Single-hop endpoint or recovery route.
func ReadEndpointRoute(dataDir, endpointID string) (EndpointRoute, error) {
	return readEndpointRoute(dataDir, endpointID, false)
}

func readEndpointRoute(dataDir, endpointID string, allowDoubleHop bool) (EndpointRoute, error) {
	endpoint, profile, err := lookupEndpoint(dataDir, endpointID)
	if err != nil {
		return EndpointRoute{}, err
	}

	if allowDoubleHop {
		err = RequireEndpointProfile(profile)
	} else {
		err = RequireSingleHop(profile)
	}
	if err != nil {
		return EndpointRoute{}, err
	}

	if !control.ValidProxyProtocol(endpoint.Protocol) || endpoint.ListenHost != control.EndpointListenHost ||
		!ValidProxyPort(strconv.Itoa(endpoint.Port)) {
		return EndpointRoute{}, errors.New("unsupported proxy endpoint: only SOCKS5 or HTTP CONNECT on " + control.EndpointListenHost + " is served")
	}

	state, err := control.LoadRuntimeState(dataDir)
	if err != nil {
		return EndpointRoute{}, err
	}

	binding, exists := state.Binding(endpoint.ProfileID)
	if !exists {
		return EndpointRoute{}, errors.New("profile has no runtime binding")
	}

	for _, rt := range state.Runtimes {
		if rt.ID == binding.RuntimeID {
			return EndpointRoute{
				EndpointID:      endpoint.ID,
				Protocol:        endpoint.Protocol,
				Port:            endpoint.Port,
				ProfileID:       endpoint.ProfileID,
				RuntimeID:       binding.RuntimeID,
				Namespace:       binding.Namespace,
				HelperEpoch:     binding.HelperEpoch,
				Provider:        rt.Provider,
				Target:          rt.Target,
				PublicKeySHA256: rt.PublicKeySHA256,
				DoubleHop:       profile.DirectDoubleHop(),
			}, nil
		}
	}

	return EndpointRoute{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "runtime not trusted")
}

// ReadEndpointPlan resolves the route and the profile's hold; both must agree.
func ReadEndpointPlan(dataDir, endpointID string, authority *control.ReservationAuthority) (EndpointPlan, error) {
	return readEndpointPlan(dataDir, endpointID, authority, false)
}

func ReadDesktopEndpointPlan(dataDir, endpointID string, authority *control.ReservationAuthority) (EndpointPlan, error) {
	return readEndpointPlan(dataDir, endpointID, authority, true)
}

func readEndpointPlan(dataDir, endpointID string, authority *control.ReservationAuthority, allowDoubleHop bool) (EndpointPlan, error) {
	route, err := readEndpointRoute(dataDir, endpointID, allowDoubleHop)
	if err != nil {
		return EndpointPlan{}, err
	}

	if route.PublicKeySHA256 != authority.Info().PublicKeySHA256 {
		return EndpointPlan{}, errors.New("runtime key mismatch")
	}

	holds, err := authority.List()
	if err != nil {
		return EndpointPlan{}, err
	}

	for _, hold := range holds {
		if hold.Owner.ProfileID != route.ProfileID {
			continue
		}

		if hold.Owner.RuntimeID != route.RuntimeID || hold.Owner.Namespace != route.Namespace ||
			hold.Owner.HelperEpoch != route.HelperEpoch || hold.PublicKeySHA256 != route.PublicKeySHA256 {
			return EndpointPlan{}, errors.New("reservation and runtime binding disagree")
		}

		return EndpointPlan{EndpointRoute: route, ReservationID: hold.ID, Owner: hold.Owner, IPv4: hold.IPv4.String()}, nil
	}

	return EndpointPlan{}, control.ErrReservationNotFound
}

func (s *Session) RequirePreparingHelper(ctx context.Context, owner control.LeaseOwner, publicKeySHA256 string) error {
	readCtx, cancel := context.WithTimeout(ctx, ProxySetupTimeout)
	info, err := s.Provider.Transport().HelperInfo(readCtx)
	cancel()

	if err != nil {
		return err
	}

	if !info.Valid() || !info.AuthorizationConfigured || info.RuntimeID != owner.RuntimeID ||
		info.HelperID != owner.HelperEpoch || info.PublicKeySHA256 != publicKeySHA256 {
		return labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "the helper that prepared the reservation is required")
	}

	return nil
}

func (s *Session) leaseBusyWait() time.Duration {
	if s.LeaseBusyWait > 0 {
		return s.LeaseBusyWait
	}

	return DefaultLeaseBusyWait
}

func (s *Session) leaseBusyGap() time.Duration {
	if s.LeaseBusyGap > 0 {
		return s.LeaseBusyGap
	}

	return DefaultLeaseBusyGap
}

// RequirePreparedLease runs before a port is bound: without the lease the helper refuses every
// CONNECT. Only a busy answer is read again; with recovering, a faulted lab passes, as the
// supervisor's first reading replaces it.
func (s *Session) RequirePreparedLease(profileID, namespace, reservationID, authorityID string, recovering bool) error {
	ctx := s.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	var deadline time.Time

	for {
		readCtx, cancel := context.WithTimeout(ctx, ProxySetupTimeout)
		lease, err := s.Provider.Transport().LeaseInfo(readCtx, profileID, namespace)
		cancel()

		code := labruntime.ErrorCode(err)

		switch {
		case err == nil:
			if lease.Prepared && lease.ProfileID == profileID && lease.Namespace == namespace &&
				lease.ReservationID == reservationID && lease.AuthorityID == authorityID {
				return nil
			}

			return labruntime.Errorf(CodeLeasePreparationUnconfirmed, "the helper holds no prepared lease for reservation "+
				reservationID+"; release it and reserve again")

		case code == labruntime.CodeLabFaulted && recovering:
			return nil

		// An earlier helperctl answers with its usage, an earlier helper as to any unknown operation.
		case code == labruntime.CodeInvalidRequest || code == labruntime.CodeOperationDisabled:
			return labruntime.Errorf(labruntime.CodeOperationDisabled,
				"the runtime's helper does not report leases; install the runtime from this build ("+err.Error()+")")

		case code != labruntime.CodeLabBusy:
			return err
		}

		if deadline.IsZero() {
			deadline = time.Now().Add(s.leaseBusyWait())
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}

		timer := time.NewTimer(min(s.leaseBusyGap(), remaining))

		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// EndpointLive is immutable: a recovery replaces it as a whole.
type EndpointLive struct {
	Plan  EndpointPlan
	Hold  control.EgressReservation
	Route ProxyRoute
}

func (s *Session) EndpointLive(endpointID string, plan EndpointPlan, authority *control.ReservationAuthority) (*EndpointLive, error) {
	dataDir := s.DataDir

	// The hold itself is looked up again when each stream is minted, just before this check; a hold
	// never changes owner.
	guard := func() error {
		current, err := readEndpointRoute(dataDir, endpointID, plan.DoubleHop)
		if err != nil {
			return err
		}

		if current != plan.EndpointRoute {
			return errors.New("endpoint binding changed; restart it with a new approval")
		}

		return nil
	}

	if err := guard(); err != nil {
		return nil, ReservationError(err)
	}

	hold, err := authority.Lookup(plan.ReservationID)
	if err != nil {
		return nil, ReservationError(err)
	}
	if !holdMatchesEndpointPlan(hold, plan) {
		return nil, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "endpoint hold does not match the approved plan")
	}
	route := ProxyRoute{ReservationID: plan.ReservationID, IdentIPv4: hold.IdentIPv4, Guard: guard,
		DNS: socks5.NewDNSCache(), Clients: NewRouteClients()}
	if plan.DoubleHop {
		route.MinimumHelperInterface = control.LabRouteTrafficInterface
	}

	return &EndpointLive{Plan: plan, Hold: hold, Route: route}, nil
}
