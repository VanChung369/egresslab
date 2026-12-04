package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type (
	endpointRoute = labops.EndpointRoute
	endpointPlan  = labops.EndpointPlan
	endpointLive  = labops.EndpointLive
)

func readEndpointRoute(dataDir, endpointID string) (endpointRoute, error) {
	return labops.ReadEndpointRoute(dataDir, endpointID)
}

func readEndpointPlan(dataDir, endpointID string, authority *control.ReservationAuthority) (endpointPlan, error) {
	return labops.ReadEndpointPlan(dataDir, endpointID, authority)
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
			return &live.Route
		}

		return nil
	}

	// Held until the listener ends: no rotation while it serves, and no second listener.
	var servingLock io.Closer

	defer func() {
		if servingLock != nil {
			_ = servingLock.Close()
		}
	}()

	credentials := func() (control.EndpointCredentials, error) {
		served, lock, err := control.ServedEndpointCredentials(s.dataDir, keys, endpointID)
		servingLock = lock

		return served, err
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
	endpoint, err := labops.LookupEndpoint(s.dataDir, endpointID)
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

func (s *session) requirePreparingHelper(ctx context.Context, owner control.LeaseOwner, publicKeySHA256 string) error {
	return s.ops().RequirePreparingHelper(ctx, owner, publicKeySHA256)
}

func (s *session) requirePreparedLease(profileID, namespace, reservationID, authorityID string, recovering bool) error {
	return s.ops().RequirePreparedLease(profileID, namespace, reservationID, authorityID, recovering)
}

func (s *session) endpointLive(endpointID string, plan endpointPlan, authority *control.ReservationAuthority) (*endpointLive, error) {
	return s.ops().EndpointLive(endpointID, plan, authority)
}
