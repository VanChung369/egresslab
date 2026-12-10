//go:build linux

package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperipc"
)

const (
	machineIDPath    = "/etc/machine-id"
	runtimeIDContext = "egresslab-runtime-id-v1"
)

// runtimeIDFrom derives an application-specific ID from machine-id, as machine-id(5) asks, so the
// raw machine-id is never disclosed. Images cloned from one installation share it.
func runtimeIDFrom(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, 64))
	if err != nil {
		return "", err
	}

	text := strings.TrimSpace(string(data))

	key, err := hex.DecodeString(text)
	if err != nil || len(key) != 16 || hex.EncodeToString(key) != text {
		return "", fmt.Errorf("%s does not hold a 128-bit machine ID", path)
	}

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(runtimeIDContext))

	return "runtime_" + hex.EncodeToString(mac.Sum(nil)[:16]), nil
}

// labBackend maps kernel errors onto the helper's sentinels, so refusals carry codes without matching text.
type labBackend struct{ *agent.SealedLabBackend }

func (b labBackend) Preflight(ctx context.Context) error {
	return classifyLabError(b.SealedLabBackend.Preflight(ctx))
}

func (b labBackend) Create(ctx context.Context) (string, error) {
	name, err := b.SealedLabBackend.Create(ctx)
	return name, classifyLabError(err)
}

func (b labBackend) Seal(ctx context.Context, name string) error {
	return classifyLabError(b.SealedLabBackend.Seal(ctx, name))
}

func (b labBackend) Verify(ctx context.Context, name string) error {
	return classifyLabError(b.SealedLabBackend.Verify(ctx, name))
}

func (b labBackend) Delete(ctx context.Context, name string) error {
	return classifyLabError(b.SealedLabBackend.Delete(ctx, name))
}

// managedLabBackend allows a new lab only beside tunnels that verify, with nothing unverified left.
type managedLabBackend struct {
	labBackend
	managed *agent.ManagedTunnelBackend
}

func (b managedLabBackend) Preflight(ctx context.Context) error {
	return classifyLabError(b.managed.Preflight(ctx))
}

func classifyLabError(err error) error {
	var sentinel error

	switch {
	case err == nil:
		return nil
	case errors.Is(err, agent.ErrKernelIncompatible):
		sentinel = helperipc.ErrLabKernelIncompatible
	case errors.Is(err, agent.ErrRecoveryRequired):
		sentinel = helperipc.ErrLabRecoveryRequired
	case errors.Is(err, agent.ErrNetNSCreateRolledBack):
		sentinel = helperipc.ErrLabCreationRolledBack
	case errors.Is(err, agent.ErrFirewallDrift):
		sentinel = helperipc.ErrLabFirewallDrift
	case errors.Is(err, agent.ErrLabNotLoopbackOnly):
		sentinel = helperipc.ErrLabTopology
	default:
		return err
	}

	return fmt.Errorf("%w: %w", sentinel, err)
}

// tunnelBackend classifies only refusals that come before anything runs (stage not found, underlay
// unavailable), so the lifecycle can leave the lab sealed; after any other failed connect the lab is faulted.
type tunnelBackend struct{ *agent.ManagedTunnelBackend }

// MultiProbePolicyPin is promoted from the embedded backend.
var (
	_ helperipc.ProbeTunnelBackend           = tunnelBackend{}
	_ helperipc.MultiProbeTunnelBackend      = tunnelBackend{}
	_ helperipc.GenerationProbeTunnelBackend = tunnelBackend{}
)

// ProbeConfigured adapts the backend's observation, so helperipc does not depend on the agent package.
func (b tunnelBackend) ProbeConfigured(ctx context.Context, namespace string) (helperipc.ProbeObservation, error) {
	result, err := b.ManagedTunnelBackend.ProbeConfigured(ctx, namespace)
	if err != nil {
		return helperipc.ProbeObservation{}, err
	}

	if result.NetworkReady {
		return helperipc.ProbeObservation{}, errors.New("diagnostic probe cannot activate networking")
	}

	return helperipc.ProbeObservation{
		IPv4:        result.IPv4,
		ObservedAt:  result.ObservedAt,
		HandshakeAt: result.HandshakeAt,
		Source:      result.Source,
	}, nil
}

// V1 evidence carries no tunnel generation.
func (b tunnelBackend) ProbeConfiguredMulti(
	ctx context.Context,
	namespace string,
) (helperipc.MultiProbeObservation, error) {
	result, err := b.ManagedTunnelBackend.ProbeConfiguredMulti(ctx, namespace)
	if err != nil {
		return helperipc.MultiProbeObservation{}, adaptProbeError(err)
	}

	return adaptMultiProbeObservation(result, false)
}

// ProbeConfiguredMultiForGeneration reports the generation the agent actually probed, never the
// one the request named.
func (b tunnelBackend) ProbeConfiguredMultiForGeneration(
	ctx context.Context,
	namespace, generation string,
) (helperipc.MultiProbeObservation, error) {
	result, err := b.ManagedTunnelBackend.ProbeConfiguredMultiForGeneration(ctx, namespace, generation)
	if err != nil {
		return helperipc.MultiProbeObservation{}, adaptProbeError(err)
	}

	return adaptMultiProbeObservation(result, true)
}

var _ helperipc.RouteProbeTunnelBackend = tunnelBackend{}

func (b tunnelBackend) ProbeConfiguredRouteForGeneration(ctx context.Context, namespace, generation string) (
	helperipc.MultiProbeObservation, helperipc.MultiProbeObservation, error,
) {
	entry, exit, err := b.ManagedTunnelBackend.ProbeConfiguredRouteForGeneration(ctx, namespace, generation)
	var empty helperipc.MultiProbeObservation
	if err != nil {
		return empty, empty, adaptProbeError(err)
	}
	entryEvidence, err := adaptMultiProbeObservation(entry, true)
	if err != nil {
		return empty, empty, err
	}
	exitEvidence, err := adaptMultiProbeObservation(exit, true)
	if err != nil {
		return empty, empty, err
	}
	return entryEvidence, exitEvidence, nil
}

var _ helperipc.RouteMonitorTunnelBackend = tunnelBackend{}

func (b tunnelBackend) ProbeMonitoredRouteExit(ctx context.Context, namespace, generation string, expectedIPv4 netip.Addr,
	overlay *helperipc.MonitorTrafficOverlay,
) (helperipc.MultiProbeObservation, error) {
	var agentOverlay *agent.MonitorTrafficOverlay
	if overlay != nil {
		agentOverlay = &agent.MonitorTrafficOverlay{UID: overlay.UID, HealthUntil: overlay.HealthUntil, Alive: overlay.Alive}
	}
	result, err := b.ManagedTunnelBackend.ProbeMonitoredRouteExit(ctx, namespace, generation, expectedIPv4, agentOverlay)
	if errors.Is(err, agent.ErrManagedTunnelGenerationMismatch) {
		return helperipc.MultiProbeObservation{}, errors.Join(helperipc.ErrRouteMonitorGenerationMismatch, err)
	}
	if errors.Is(err, agent.ErrManagedTunnelUncertain) || errors.Is(err, agent.ErrManagedProbeFailed) {
		return helperipc.MultiProbeObservation{}, err
	}
	if err != nil {
		return helperipc.MultiProbeObservation{}, adaptProbeError(err)
	}
	return adaptMultiProbeObservation(result, true)
}

func (b tunnelBackend) ProbeConfiguredMultiForGenerationWithOverlay(
	ctx context.Context,
	namespace, generation string,
	overlay helperipc.MonitorTrafficOverlay,
) (helperipc.MultiProbeObservation, error) {
	result, err := b.ManagedTunnelBackend.ProbeConfiguredMultiForGenerationWithOverlay(ctx, namespace, generation,
		agent.MonitorTrafficOverlay{UID: overlay.UID, HealthUntil: overlay.HealthUntil, Alive: overlay.Alive})
	if err != nil {
		return helperipc.MultiProbeObservation{}, adaptProbeError(err)
	}

	return adaptMultiProbeObservation(result, true)
}

// adaptProbeError keeps a source that gave no answer, with the tunnel unchanged, apart from a failure.
func adaptProbeError(err error) error {
	if errors.Is(err, agent.ErrManagedProbeSourceUnavailable) {
		return fmt.Errorf("%w: %w", helperipc.ErrProbeSourceUnavailable, err)
	}

	return err
}

func adaptMultiProbeObservation(
	result agent.ManagedMultiProbeObservation,
	withGeneration bool,
) (helperipc.MultiProbeObservation, error) {
	if result.NetworkReady {
		return helperipc.MultiProbeObservation{}, errors.New("diagnostic probe cannot activate networking")
	}

	sources := make([]helperipc.MultiProbeSourceObservation, 0, len(result.Sources))
	for _, source := range result.Sources {
		sources = append(sources, helperipc.MultiProbeSourceObservation{
			Source:          source.Source,
			DestinationIPv4: source.DestinationIPv4,
			IPv4:            source.IPv4,
			ObservedAt:      source.ObservedAt,
		})
	}

	observation := helperipc.MultiProbeObservation{
		IPv4:        result.IPv4,
		StartedAt:   result.StartedAt,
		FinishedAt:  result.FinishedAt,
		ObservedAt:  result.ObservedAt,
		HandshakeAt: result.HandshakeAt,
		Sources:     sources,
	}

	if withGeneration {
		observation.TunnelGeneration = result.TunnelGeneration
	}

	return observation, nil
}

// WithTrafficWindow maps the agent's refusal before opening onto the lifecycle's retryable one.
func (b tunnelBackend) WithTrafficWindow(
	ctx context.Context,
	namespace, generation string,
	expectedIP netip.Addr,
	uid uint32,
	healthUntil time.Time,
	run func(context.Context) error,
) error {
	return adaptTrafficWindowError(b.ManagedTunnelBackend.WithTrafficWindow(ctx, namespace, generation, expectedIP, uid,
		healthUntil, run))
}

// adaptTrafficWindowError never reports a gate that may have opened as refused before opening.
func adaptTrafficWindowError(err error) error {
	switch {
	case errors.Is(err, agent.ErrTrafficGate):
		return err
	case errors.Is(err, agent.ErrTrafficGateTooLate):
		return fmt.Errorf("%w: %w", helperipc.ErrTrafficWindowTooLate, err)
	case errors.Is(err, agent.ErrTrafficGateBusy):
		return fmt.Errorf("%w: %w", helperipc.ErrTrafficWindowBusy, err)
	}

	return err
}

func (b tunnelBackend) ConnectStage(ctx context.Context, profileID, namespace, stageID string) error {
	return adaptConnectError(b.ManagedTunnelBackend.ConnectStage(ctx, profileID, namespace, stageID))
}

func (b tunnelBackend) ConnectRouteStage(ctx context.Context, profileID, namespace, entryID, exitID string) error {
	return adaptConnectError(b.ManagedTunnelBackend.ConnectRouteStage(ctx, profileID, namespace, entryID, exitID))
}

func adaptConnectError(err error) error {
	if errors.Is(err, agent.ErrWGStageNotFound) {
		return fmt.Errorf("%w: %w", helperipc.ErrStageNotFound, err)
	}

	if errors.Is(err, agent.ErrManagedUnderlayUnavailable) {
		return fmt.Errorf("%w: %w", helperipc.ErrUnderlayUnavailable, err)
	}

	return err
}
