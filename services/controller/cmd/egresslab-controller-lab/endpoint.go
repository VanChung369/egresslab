package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
	"github.com/VanChung369/egresslab/services/controller/internal/socks5"
)

// endpointRoute is what the stored endpoint, the profile's runtime binding and the trusted runtime
// say, without the reservation journal.
type endpointRoute struct {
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
}

// endpointPlan is a route resolved to the profile's current durable hold. It authorizes nothing by
// itself.
type endpointPlan struct {
	endpointRoute
	ReservationID string
	Owner         control.LeaseOwner
	IPv4          string
}

func lookupEndpoint(dataDir, endpointID string) (control.ProxyEndpoint, error) {
	if !control.ValidEndpointID(endpointID) {
		return control.ProxyEndpoint{}, control.ErrValidation
	}

	store, err := control.NewStore(filepath.Join(dataDir, "state.json"))
	if err != nil {
		return control.ProxyEndpoint{}, err
	}

	for _, item := range store.Endpoints() {
		if item.ID == endpointID {
			return item, nil
		}
	}

	return control.ProxyEndpoint{}, control.ErrNotFound
}

func readEndpointRoute(dataDir, endpointID string) (endpointRoute, error) {
	endpoint, err := lookupEndpoint(dataDir, endpointID)
	if err != nil {
		return endpointRoute{}, err
	}

	if (endpoint.Protocol != "socks5" && endpoint.Protocol != "http-connect") || endpoint.ListenHost != "127.0.0.1" ||
		!validSocksPort(strconv.Itoa(endpoint.Port)) {
		return endpointRoute{}, errors.New("unsupported proxy endpoint: only SOCKS5 or HTTP CONNECT on 127.0.0.1 is served")
	}

	state, err := control.LoadRuntimeState(dataDir)
	if err != nil {
		return endpointRoute{}, err
	}

	binding, exists := state.Binding(endpoint.ProfileID)
	if !exists {
		return endpointRoute{}, errors.New("profile has no runtime binding")
	}

	for _, rt := range state.Runtimes {
		if rt.ID == binding.RuntimeID {
			return endpointRoute{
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
			}, nil
		}
	}

	return endpointRoute{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "runtime not trusted")
}

// readEndpointPlan resolves the route and the profile's hold; both must agree.
func readEndpointPlan(dataDir, endpointID string, authority *control.ReservationAuthority) (endpointPlan, error) {
	route, err := readEndpointRoute(dataDir, endpointID)
	if err != nil {
		return endpointPlan{}, err
	}

	if route.PublicKeySHA256 != authority.Info().PublicKeySHA256 {
		return endpointPlan{}, errors.New("runtime key mismatch")
	}

	holds, err := authority.List()
	if err != nil {
		return endpointPlan{}, err
	}

	for _, hold := range holds {
		if hold.Owner.ProfileID != route.ProfileID {
			continue
		}

		if hold.Owner.RuntimeID != route.RuntimeID || hold.Owner.Namespace != route.Namespace ||
			hold.Owner.HelperEpoch != route.HelperEpoch || hold.PublicKeySHA256 != route.PublicKeySHA256 {
			return endpointPlan{}, errors.New("reservation and runtime binding disagree")
		}

		return endpointPlan{endpointRoute: route, ReservationID: hold.ID, Owner: hold.Owner, IPv4: hold.IPv4.String()}, nil
	}

	return endpointPlan{}, control.ErrReservationNotFound
}

// serveEndpoint serves a stored endpoint on its own runtime, pinned to the hold and generation
// approved at start. Without automatic recovery, a later hold for the profile needs a new, approved
// start; with it (policy.enabled), a fault of that route is replaced as the policy approved.
func (s *session) serveEndpoint(endpointID string, policy recoveryPolicy) error {
	authority, keys, err := s.openReservationAuthority()
	if err != nil {
		return err
	}

	plan, err := readEndpointPlan(s.dataDir, endpointID, authority)
	if err != nil {
		return reservationCommandError(err)
	}

	// One supervisor per profile, next to the holds. Several endpoints of a profile can still be
	// served, all but one without -recover.
	if policy.enabled {
		root, err := s.d.reservationRoot()
		if err != nil {
			return errors.Join(control.ErrReservationUnavailable, err)
		}

		owner, err := control.LockProfileRecovery(root, plan.ProfileID)
		if err != nil {
			return fmt.Errorf("profile %s: %w", plan.ProfileID, err)
		}
		defer owner.Close()
	}

	var options labruntime.Options

	switch plan.Provider {
	case "lima":
		options.LimaInstance = plan.Target
	case "wsl":
		options.WSLDistro = plan.Target
	case "native":
	default:
		return errors.New("unsupported runtime provider")
	}

	if s.provider, err = s.d.newRuntime(plan.Provider, options); err != nil {
		return err
	}

	if s.provider.Kind() != plan.Provider || s.provider.Target() != plan.Target {
		return errors.New("selected runtime does not match the endpoint")
	}

	if err := s.requirePreparingHelper(context.Background(), plan.Owner, plan.PublicKeySHA256); err != nil {
		return err
	}

	if err := s.requirePreparedLease(plan.ProfileID, plan.Namespace, plan.ReservationID, authority.Info().ID,
		policy.enabled); err != nil {
		return err
	}

	live, err := s.endpointLive(endpointID, plan, authority)
	if err != nil {
		return err
	}

	var current atomic.Pointer[endpointLive]
	current.Store(live)

	route := func() *proxyRoute {
		if live := current.Load(); live != nil {
			return &live.route
		}

		return nil
	}

	credentials := func() (control.EndpointCredentials, error) {
		return control.LoadEndpointCredentials(s.dataDir, keys, endpointID)
	}

	if !policy.enabled {
		return s.serveProxy(strconv.Itoa(plan.Port), plan.Protocol, credentials, authority, keys, route)
	}

	parent := s.ctx
	if parent == nil {
		parent = context.Background()
	}

	// One interrupt stops the listener and the supervisor together: no recovery step starts after it.
	signalled, stopSignals := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	ctx, stop := context.WithCancel(signalled)
	defer stop()

	var (
		supervisor sync.WaitGroup
		stopped    error // why the supervisor stopped the endpoint
	)

	supervisor.Add(1)

	go func() {
		defer supervisor.Done()

		// Only a reason found while the endpoint still ran is the supervisor's own; anything after the
		// listener ended or a signal came is just that interruption.
		if err := s.superviseEndpoint(ctx, endpointID, authority, &current, policy); err != nil && ctx.Err() == nil {
			stopped = err
			stop()
		}
	}()

	serving := *s
	serving.ctx = ctx
	err = serving.serveProxy(strconv.Itoa(plan.Port), plan.Protocol, credentials, authority, keys, route)

	stop()
	supervisor.Wait()

	if stopped != nil {
		return stopped
	}

	return err
}

// endpointCredentials prints a stored endpoint's credentials, after replacing them when rotate is
// set. Local only: it reaches neither a runtime nor the reservation authority.
func (s *session) endpointCredentials(endpointID string, rotate bool) error {
	endpoint, err := lookupEndpoint(s.dataDir, endpointID)
	if err != nil {
		return err
	}

	keys, err := s.d.openKeys(s.dataDir)
	if err != nil {
		return err
	}

	load := control.LoadEndpointCredentials
	if rotate {
		load = control.RotateEndpointCredentials
	}

	credentials, err := load(s.dataDir, keys, endpoint.ID)
	if err != nil {
		return err
	}

	err = s.print(struct {
		EndpointID string `json:"endpoint_id"`
		Protocol   string `json:"protocol"`
		Listen     string `json:"listen"`
		control.EndpointCredentials
		Rotated bool `json:"rotated"`
	}{endpoint.ID, endpoint.Protocol, net.JoinHostPort(endpoint.ListenHost, strconv.Itoa(endpoint.Port)), credentials, rotate})

	// Like a hold's receipt: a lost printout must not read as a refused rotation.
	if err != nil && rotate {
		return fmt.Errorf("credentials rotated but not printed; run endpoint-credentials: %w", err)
	}

	return err
}

// requirePreparingHelper requires the runtime's helper to be the one that prepared the hold.
func (s *session) requirePreparingHelper(ctx context.Context, owner control.LeaseOwner, publicKeySHA256 string) error {
	readCtx, cancel := context.WithTimeout(ctx, proxySetupTimeout)
	info, err := s.provider.Transport().HelperInfo(readCtx)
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

// requirePreparedLease requires the helper to hold the prepared lease of the hold before a port is
// bound: without it, the helper refuses every CONNECT. Only a busy answer is read again, for up to
// recoveryBusyWait. With recovering, a faulted lab passes: the supervisor's first reading replaces it.
func (s *session) requirePreparedLease(profileID, namespace, reservationID, authorityID string, recovering bool) error {
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	var deadline time.Time

	for {
		readCtx, cancel := context.WithTimeout(ctx, proxySetupTimeout)
		lease, err := s.provider.Transport().LeaseInfo(readCtx, profileID, namespace)
		cancel()

		code := labruntime.ErrorCode(err)

		switch {
		case err == nil:
			if lease.Prepared && lease.ProfileID == profileID && lease.Namespace == namespace &&
				lease.ReservationID == reservationID && lease.AuthorityID == authorityID {
				return nil
			}

			return labruntime.Errorf(codeLeasePreparationUnconfirmed, "the helper holds no prepared lease for reservation "+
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
			deadline = time.Now().Add(recoveryBusyWait)
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}

		timer := time.NewTimer(min(recoveryBusyGap, remaining))

		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// endpointLive is one immutable route of a served endpoint: the plan, its hold and what a CONNECT
// needs. A recovery replaces it as a whole.
type endpointLive struct {
	plan  endpointPlan
	hold  control.EgressReservation
	route proxyRoute
}

func (s *session) endpointLive(endpointID string, plan endpointPlan, authority *control.ReservationAuthority) (*endpointLive, error) {
	// The hold itself is looked up again when each stream is minted, just before this check; a hold
	// never changes owner.
	guard := func() error {
		current, err := readEndpointRoute(s.dataDir, endpointID)
		if err != nil {
			return err
		}

		if current != plan.endpointRoute {
			return errors.New("endpoint binding changed; restart it with a new approval")
		}

		return nil
	}

	if err := guard(); err != nil {
		return nil, reservationCommandError(err)
	}

	hold, err := authority.Lookup(plan.ReservationID)
	if err != nil {
		return nil, reservationCommandError(err)
	}

	return &endpointLive{
		plan:  plan,
		hold:  hold,
		route: proxyRoute{reservationID: plan.ReservationID, identIPv4: hold.IdentIPv4, guard: guard, dns: socks5.NewDNSCache()},
	}, nil
}
