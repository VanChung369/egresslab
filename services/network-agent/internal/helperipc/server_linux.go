//go:build linux

package helperipc

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	controlConnections = 8 // reserved for the control plane, beside maxProxyStreams general slots
	pendingConnections = maxProxyStreams + controlConnections
	maxRecoveryItems   = 128
	requestTimeout     = 5 * time.Second
	scanTimeout        = 3 * time.Second
)

// Only short, plain operation names are echoed back to the client.
var echoableOperation = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,31}$`)

type RecoveryScanner func(context.Context) ([]RecoveryItem, error)

// ServerOptions selects what the helper answers. A nil Verifier disables authorization, a nil
// Labs the lab lifecycle, a nil ReadStage the managed vault, a nil StageConfig the online import.
type ServerOptions struct {
	Scan        RecoveryScanner
	Verifier    *helperauth.Verifier
	Labs        *LabLifecycle
	RuntimeID   string
	ReadStage   StageReader
	StageConfig ConfigStager

	ReadRouteStage   RouteStageReader
	StageRouteConfig RouteConfigStager

	ReadEpochRecovery EpochRecoveryReader

	// The proxy data plane: the dedicated proxy user and its dial worker, from trusted startup flags.
	ProxyUID  uint32
	ProxyDial ProxyDialer

	// ProxyDialTrace logs each stream request's stages and timings (dialtrace); it changes nothing else.
	ProxyDialTrace bool
}

// Serve answers without authorization. The caller owns socket creation and permissions; a peer whose
// SO_PEERCRED UID is not allowedUID is closed before anything is read from it.
func Serve(ctx context.Context, listener *net.UnixListener, allowedUID uint32, scan RecoveryScanner) error {
	return ServeWith(ctx, listener, allowedUID, ServerOptions{Scan: scan})
}

func ServeAuthorized(ctx context.Context, listener *net.UnixListener, allowedUID uint32, scan RecoveryScanner, v *helperauth.Verifier) error {
	return ServeWith(ctx, listener, allowedUID, ServerOptions{Scan: scan, Verifier: v})
}

func ServeLifecycle(
	ctx context.Context,
	listener *net.UnixListener,
	allowedUID uint32,
	scan RecoveryScanner,
	v *helperauth.Verifier,
	labs *LabLifecycle,
) error {
	return ServeWith(ctx, listener, allowedUID, ServerOptions{Scan: scan, Verifier: v, Labs: labs})
}

// ServeWith returns after all workers finish; the caller then runs Labs.Close.
func ServeWith(ctx context.Context, listener *net.UnixListener, allowedUID uint32, opts ServerOptions) error {
	if opts.Labs != nil && opts.Verifier == nil {
		return errors.New("lab lifecycle requires authorization")
	}

	if opts.ReadStage != nil && (opts.Labs == nil || opts.Verifier == nil) {
		return errors.New("managed vault requires authorized lab lifecycle")
	}

	if opts.StageConfig != nil && opts.ReadStage == nil {
		return errors.New("config staging requires the managed vault")
	}
	if (opts.ReadRouteStage != nil || opts.StageRouteConfig != nil) &&
		(opts.ReadStage == nil || opts.StageConfig == nil || opts.ReadRouteStage == nil || opts.StageRouteConfig == nil) {
		return errors.New("route staging requires the managed vault and both route stage callbacks")
	}

	if opts.RuntimeID != "" && !ValidRuntimeID(opts.RuntimeID) {
		return errors.New("invalid runtime ID")
	}

	if opts.ProxyDial != nil && (opts.Labs == nil || opts.Verifier == nil || opts.ProxyUID == 0 ||
		opts.ProxyUID == ^uint32(0)) {
		return errors.New("proxy streams require the authorized lab lifecycle and a proxy UID")
	}

	if opts.ProxyDialTrace && opts.ProxyDial == nil {
		return errors.New("the proxy dial trace requires proxy streams")
	}

	if opts.ReadEpochRecovery != nil && (opts.Verifier == nil || opts.RuntimeID == "") {
		return errors.New("reboot recovery requires authorization and a runtime identity")
	}

	if listener == nil || allowedUID == 0 {
		return errors.New("invalid helper listener or client UID")
	}

	ctx, cancel := context.WithCancel(ctx)

	done := make(chan struct{})
	defer close(done)
	defer listener.Close()

	go func() {
		select {
		case <-ctx.Done():
			listener.Close()
		case <-done:
		}
	}()

	slots := newConnectionSlots(pendingConnections, maxProxyStreams, controlConnections)
	pending := newPendingReadPool(slots)

	// However the loop ends, the workers are canceled before they are waited for.
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()

	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept helper IPC: %w", err)
		}

		read := pending.admitPeer(ctx, conn, allowedUID)
		if read == nil {
			_ = conn.Close()
			continue
		}

		workers.Add(1)

		go func() {
			defer workers.Done()

			handle(ctx, conn, allowedUID, opts, slots, read)
		}()
	}
}

func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}

	var uid uint32
	var optErr error

	if err := raw.Control(func(fd uintptr) {
		var cred *syscall.Ucred

		cred, optErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if optErr == nil {
			uid = cred.Uid
		}
	}); err != nil {
		return 0, err
	}

	return uid, optErr
}

// handle holds a slot from the accept until its connection is closed: the pending one, handed over
// only once the general or the reserved one is held, so at most pendingConnections + maxProxyStreams +
// controlConnections connections are handled at once.
func handle(ctx context.Context, conn *net.UnixConn, allowedUID uint32, opts ServerOptions, slots *connectionSlots,
	pending *pendingRead) {
	releasePending := pending.release

	closeThen := func(release func()) func() {
		return func() {
			_ = conn.Close()
			release()
		}
	}

	defer closeThen(releasePending)()

	// The peer is authenticated before anything is read; an unauthorized one gets no response.
	uid, err := peerUID(conn)
	if err != nil || uid != allowedUID {
		return
	}

	// Shutdown interrupts an incomplete request.
	stopPendingRead := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopPendingRead()

	if ctx.Err() != nil {
		return
	}

	if err := conn.SetDeadline(time.Now().Add(requestTimeout)); err != nil {
		return
	}

	var req Request
	defer func() { clear(req.Config) }()

	readErr := ReadFrame(conn, &req)

	// A reclaimed connection's request is never handled, even one read in full.
	if !pending.complete() {
		return
	}

	if readErr != nil {
		// Do not echo anything from a frame that failed to parse.
		if ctx.Err() == nil {
			_ = WriteFrame(conn, Response{Version: Version, Code: CodeInvalidRequest, Error: "invalid request frame"})
		}

		return
	}

	// The request is read: shutdown no longer closes the connection under an admitted operation.
	if !stopPendingRead() || ctx.Err() != nil {
		return
	}

	// A proxy stream keeps the connection: an ack, then raw TCP bytes.
	if req.Operation == helperauth.OpOpenProxyStream {
		if opts.ProxyDial == nil || opts.Labs == nil || opts.Verifier == nil {
			_ = WriteFrame(conn, ProxyStreamAck{Version: Version, Operation: req.Operation, Code: CodeOperationDisabled})
			return
		}

		if len(req.Config) != 0 {
			_ = WriteFrame(conn, ProxyStreamAck{Version: Version, Operation: req.Operation, Code: CodeInvalidRequest})
			return
		}

		// Its general slot is taken only once the request is proven signed.
		takeStream := func() (func(), bool) {
			release, acquired := slots.tryStream()
			if !acquired {
				return nil, false
			}

			releasePending()

			return closeThen(release), true
		}

		opts.Labs.serveProxyStream(ctx, conn, req, opts.Verifier, opts.RuntimeID, opts.ProxyUID, opts.ProxyDial,
			takeStream, opts.ProxyDialTrace)

		return
	}

	// An explicit refusal: nothing was done, and the client may ask again.
	releaseSlot, admitted := slots.tryControl()
	if !admitted {
		resp := Response{Version: Version, Code: CodeLabBusy, Error: "helper connections busy"}
		if echoableOperation.MatchString(req.Operation) {
			resp.Operation = req.Operation
		}

		_ = WriteFrame(conn, resp)

		return
	}
	defer closeThen(releaseSlot)()

	releasePending()

	if duration := operationResponseTimeout(req.Operation); duration > 0 {
		if err := conn.SetWriteDeadline(time.Now().Add(duration)); err != nil {
			return
		}
	}

	resp := respond(ctx, req, opts)

	if err := WriteFrame(conn, resp); errors.Is(err, ErrInvalidFrame) {
		_ = WriteFrame(conn, Response{
			Version:   Version,
			Operation: resp.Operation,
			Code:      CodeInternal,
			Error:     "response too large",
		})
	}
}

// A restart would lose the retirement record, so the generic advice to restart does not apply.
const revocationUncertainMessage = "revocation not confirmed; keep the helper running, since a restart loses " +
	"the retirement record: inspect list-labs and recover-scan, then confirm with a new signed revocation"

func respond(ctx context.Context, req Request, opts ServerOptions) Response {
	resp := Response{Version: Version, NetworkReady: false}

	if echoableOperation.MatchString(req.Operation) {
		resp.Operation = req.Operation
	}

	refuse := func(code, message string) Response {
		resp.Code, resp.Error = code, message
		return resp
	}

	if req.Version != Version {
		return refuse(CodeInvalidRequest, "unsupported protocol version")
	}

	if len(req.Config) != 0 && req.Operation != helperauth.OpStageWireGuardConfig && req.Operation != helperauth.OpStageRouteWireGuard {
		return refuse(CodeInvalidRequest, "unexpected config")
	}

	hasAuthFields := req.Intent != nil || req.Capability != nil
	v, labs := opts.Verifier, opts.Labs

	switch req.Operation {
	case OpPing, OpRecoverScan, OpHelperInfo, OpListLabs, OpMultiProbePolicy:
		if hasAuthFields {
			return refuse(CodeInvalidRequest, "unexpected authorization fields")
		}
	}

	switch req.Operation {
	case OpPing:
		resp.OK = true

	case OpRecoverScan:
		if opts.Scan == nil {
			return refuse(CodeOperationDisabled, "recovery scanner unavailable")
		}

		scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
		items, err := opts.Scan(scanCtx)
		cancel()

		// Scanner errors stay on the helper side; they can name internal paths.
		if err != nil || len(items) > maxRecoveryItems {
			return refuse(CodeInternal, "recovery scan failed")
		}

		resp.OK = true
		resp.Items = items

	case OpHelperInfo:
		// Identity handles a nil verifier: an unconfigured helper still answers.
		helperID, fingerprint := v.Identity()
		level := HelperInterface
		if v != nil {
			switch {
			case labs.routeTrafficEnabled() && opts.ProxyDial != nil && opts.ProxyUID != 0 && opts.ProxyUID != ^uint32(0):
				level = RouteTrafficInterface
			case labs.routeMonitorEnabled():
				level = RouteMonitorInterface
			case labs.routeProbeOperationEnabled():
				level = RouteProbeInterface
			}
		}

		resp.Info = &HelperInfo{
			AuthorizationConfigured: v != nil,
			HelperID:                helperID,
			PublicKeySHA256:         fingerprint,
			RuntimeID:               opts.RuntimeID,
			Interface:               level,
		}
		resp.OK = true

	case OpMultiProbePolicy:
		if labs == nil || labs.multiProbes == nil || v == nil {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}

		policyCtx, cancel := context.WithTimeout(ctx, scanTimeout)
		policy, err := labs.readMultiProbePolicy(policyCtx, v, opts.RuntimeID)
		cancel()

		if err != nil {
			code := labCode(err)
			return refuse(code, labMessages[code])
		}

		resp.OK = true
		resp.MultiProbePolicy = &policy

	case OpMultiProbeTarget, OpRouteProbeTarget:
		// Read-only, but it names a lab: an intent, never a capability.
		if req.Capability != nil || !validMultiProbeTargetIntent(req.Intent) || req.Operation != req.Intent.Operation {
			return refuse(CodeInvalidRequest, "invalid multi-source target request")
		}

		if labs == nil || labs.generationProbes == nil || v == nil ||
			req.Operation == OpRouteProbeTarget && !labs.routeProbeOperationEnabled() {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}

		targetCtx, cancel := context.WithTimeout(ctx, scanTimeout)
		target, err := labs.readMultiProbeTarget(targetCtx, req.Intent, v, opts.RuntimeID)
		cancel()

		if err != nil {
			code := labCode(err)
			return refuse(code, labMessages[code])
		}

		resp.OK = true
		resp.MultiProbeTarget = &target

	case OpLeaseInfo:
		if req.Capability != nil || !validLeaseInfoIntent(req.Intent) {
			return refuse(CodeInvalidRequest, "invalid lease request")
		}

		if labs == nil {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}

		leaseCtx, cancel := context.WithTimeout(ctx, scanTimeout)
		lease, err := labs.readLeaseInfo(leaseCtx, req.Intent)
		cancel()

		if err != nil {
			code := labCode(err)
			return refuse(code, labMessages[code])
		}

		resp.OK = true
		resp.Lease = &lease

	case OpAuthorizeCheck:
		if v == nil || req.Intent == nil || req.Capability == nil {
			return refuse(CodeOperationDisabled, "authorization unavailable")
		}

		// Do not tell the client whether the signature, binding, expiry or nonce failed.
		if err := v.VerifyAndConsume(*req.Capability, *req.Intent); err != nil {
			return refuse(CodeAuthorizationDenied, "authorization denied")
		}

		// Dry-run only: nothing is executed for an accepted capability.
		resp.OK = true

	case OpStageInfo, OpRouteStageInfo:
		readStage := opts.ReadStage
		valid := validStageIntent(req.Intent)
		if req.Operation == OpRouteStageInfo {
			valid = validRouteStageIntent(req.Intent)
			readStage = nil
			if opts.ReadRouteStage != nil {
				readStage = func(profileID string) (StageInfo, error) {
					return opts.ReadRouteStage(profileID, req.Intent.StageRole)
				}
			}
		}
		if req.Capability != nil || !valid {
			return refuse(CodeInvalidRequest, "invalid stage request")
		}

		if readStage == nil {
			return refuse(CodeOperationDisabled, "managed vault not enabled")
		}

		stage, err := readStage(req.Intent.ProfileID)
		if errors.Is(err, ErrStageNotFound) {
			return refuse(CodeStageNotFound, "WireGuard stage not found")
		}

		if err != nil || !validStageInfo(&stage, req.Intent.ProfileID) || stage.Role != req.Intent.StageRole {
			log.Printf("stage info: %v", err)
			return refuse(CodeInternal, "stage metadata unavailable")
		}

		resp.OK = true
		resp.Stage = &stage

	case helperauth.OpStageWireGuardConfig, helperauth.OpStageRouteWireGuard:
		stager := opts.StageConfig
		if req.Operation == helperauth.OpStageRouteWireGuard {
			stager = nil
			if opts.StageRouteConfig != nil {
				stager = func(profileID string, config []byte) (StageInfo, error) {
					return opts.StageRouteConfig(profileID, req.Intent.StageRole, config)
				}
			}
		}
		if stager == nil || labs == nil || v == nil {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}

		if ctx.Err() != nil {
			return refuse(CodeRuntimeUnavailable, "helper is shutting down")
		}

		stage, err := labs.stageConfig(req, v, stager)
		clear(req.Config)

		if err != nil {
			code := labCode(err)
			if code == CodeInternal || code == CodeStateUncertain {
				log.Printf("config staging: %s: %v", code, err)
			}

			return refuse(code, labMessages[code])
		}

		resp.OK = true
		resp.Stage = &stage

	case OpListLabs:
		if labs == nil {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}

		items, err := labs.snapshot()
		if err != nil {
			return refuse(labCode(err), "lab registry unavailable")
		}

		resp.OK = true
		resp.Labs = items

	case helperauth.OpReserveEgressCandidate, helperauth.OpReserveRouteEgressCandidate:
		if labs == nil || labs.generationProbes == nil || v == nil ||
			req.Operation == helperauth.OpReserveRouteEgressCandidate && !labs.routeProbeOperationEnabled() {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}

		if ctx.Err() != nil {
			return refuse(CodeRuntimeUnavailable, "helper is shutting down")
		}

		candidateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lifecycleTimeout)
		candidate, err := labs.reserveEgressCandidate(candidateCtx, req, v, opts.RuntimeID)
		cancel()

		if err != nil {
			code := labCode(err)
			if code != CodeAuthorizationDenied && code != CodeEvidenceUnavailable {
				log.Printf("egress candidate reservation: %s: %v", code, err)
			}

			return refuse(code, labMessages[code])
		}

		resp.OK = true
		resp.Candidate = &candidate

	case helperauth.OpPrepareEgressLease:
		if labs == nil || labs.generationProbes == nil || v == nil {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}

		if ctx.Err() != nil {
			return refuse(CodeRuntimeUnavailable, "helper is shutting down")
		}

		prepareCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lifecycleTimeout)
		lease, err := labs.prepareEgressLease(prepareCtx, req, v, opts.RuntimeID)
		cancel()

		if err != nil {
			code := labCode(err)
			if code != CodeAuthorizationDenied && code != CodeEvidenceUnavailable {
				log.Printf("egress lease preparation: %s: %v", code, err)
			}

			return refuse(code, labMessages[code])
		}

		// network_ready stays false: a prepared lease opens nothing.
		resp.OK = true
		resp.PreparedLease = &lease

	case helperauth.OpRevokeEgressLease:
		if labs == nil || labs.generationProbes == nil || v == nil {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}

		if ctx.Err() != nil {
			return refuse(CodeRuntimeUnavailable, "helper is shutting down")
		}

		// Shutdown waits for the bounded cleanup, like the lifecycle operations.
		revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lifecycleTimeout)
		receipt, err := labs.revokeEgressLease(revokeCtx, req, v, opts.RuntimeID)
		cancel()

		if err != nil {
			code := labCode(err)
			if code != CodeAuthorizationDenied {
				log.Printf("egress lease revocation: %s: %v", code, err)
			}

			if code == CodeStateUncertain {
				return refuse(code, revocationUncertainMessage)
			}

			return refuse(code, labMessages[code])
		}

		resp.OK = true
		resp.RevokedLease = &receipt

	case helperauth.OpRecoverRetiredGeneration:
		if opts.ReadEpochRecovery == nil || v == nil {
			return refuse(CodeOperationDisabled, "reboot recovery not enabled")
		}

		receipt, err := recoverRetiredGeneration(ctx, req, v, opts.RuntimeID, opts.ReadEpochRecovery)
		if err != nil {
			code := labCode(err)
			log.Printf("generation recovery: %s: %v", code, err)

			return refuse(code, labMessages[code])
		}

		resp.OK = true
		resp.RevokedLease = &receipt

	case helperauth.OpPermitProbe:
		if labs == nil || labs.probes == nil || labs.multiProbes != nil {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}

		if ctx.Err() != nil {
			return refuse(CodeRuntimeUnavailable, "helper is shutting down")
		}

		// Like the lifecycle operations, shutdown waits for a running probe and its cleanup.
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lifecycleTimeout)
		info, err := labs.executeProbe(probeCtx, req, v)
		cancel()

		if err != nil {
			code := labCode(err)
			if code != CodeAuthorizationDenied {
				log.Printf("managed probe: %s: %v", code, err)
			}

			return refuse(code, labMessages[code])
		}

		resp.OK = true
		resp.Probe = &info

	case helperauth.OpPermitMultiProbe, helperauth.OpPermitMultiProbeV2:
		if !labs.multiProbeOperationEnabled(req.Operation) {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}

		if ctx.Err() != nil {
			return refuse(CodeRuntimeUnavailable, "helper is shutting down")
		}

		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lifecycleTimeout)
		info, err := labs.executeMultiProbe(probeCtx, req, v)
		cancel()

		if err != nil {
			code := labCode(err)
			if code != CodeAuthorizationDenied {
				log.Printf("managed multi-source probe: %s: %v", code, err)
			}

			return refuse(code, labMessages[code])
		}

		resp.OK = true
		resp.MultiProbe = &info

	case helperauth.OpPermitRouteProbe:
		if !labs.routeProbeOperationEnabled() || v == nil {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}
		if ctx.Err() != nil {
			return refuse(CodeRuntimeUnavailable, "helper is shutting down")
		}
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lifecycleTimeout)
		info, err := labs.executeRouteProbe(probeCtx, req, v)
		cancel()
		if err != nil {
			code := labCode(err)
			if code != CodeAuthorizationDenied {
				log.Printf("managed route probe: %s: %v", code, err)
			}
			return refuse(code, labMessages[code])
		}
		resp.OK = true
		resp.RouteProbe = &info

	case helperauth.OpCreateLab, OpVerifyLab, OpDeleteLab, helperauth.OpConnectTunnel, helperauth.OpConnectRoute, OpDisconnect:
		if labs == nil || (isTunnelOp(req.Operation) && labs.tunnels == nil) {
			return refuse(CodeOperationDisabled, "operation not enabled")
		}
		if req.Operation == helperauth.OpConnectRoute {
			if _, enabled := labs.tunnels.(RouteTunnelBackend); !enabled || labs.generationProbes == nil || opts.StageRouteConfig == nil {
				return refuse(CodeOperationDisabled, "operation not enabled")
			}
		}

		if ctx.Err() != nil {
			return refuse(CodeRuntimeUnavailable, "helper is shutting down")
		}

		// Shutdown must not kill a kernel command halfway (after "ip netns add" but before
		// ownership is recorded); the server waits for the operation instead.
		labCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lifecycleTimeout)
		lab, err := labs.executeWithAdmission(ctx, labCtx, req, v)
		cancel()

		if err != nil {
			code := labCode(err)
			if code != CodeAuthorizationDenied {
				log.Printf("lab lifecycle %s: %s: %v", req.Operation, code, err)
			}

			return refuse(code, labMessages[code])
		}

		resp.OK = true
		resp.Lab = &lab

	default:
		// Unknown operations stay disabled, with or without a valid capability.
		return refuse(CodeOperationDisabled, "operation not enabled")
	}

	return resp
}

func isTunnelOp(op string) bool {
	return op == helperauth.OpConnectTunnel || op == helperauth.OpConnectRoute || op == OpDisconnect
}
