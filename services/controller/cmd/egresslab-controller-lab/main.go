// Command egresslab-controller-lab: -approve is an operator confirmation, not user authentication.
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type deps struct {
	openKeys   func(dataDir string) (keystore.KeyStore, error)
	newRuntime func(kind string, opts labruntime.Options) (labruntime.RuntimeProvider, error)
	now        func() time.Time
	stdout     io.Writer
	stdin      io.Reader

	// reservationRoot is injected for tests only; there is no flag for it.
	reservationRoot func() (string, error)
}

var approvalRequired = map[string]bool{
	"create-lab": true, "delete-lab": true, "trust-runtime": true, "untrust-runtime": true, "abandon-runtime": true, "unbind-profile": true,
	"connect-tunnel": true, "disconnect": true, "probe-egress": true, "probe-egress-multi": true,
	"create-route-lab": true, "connect-route": true, "route-stage-config": true,
	"init-reservations": true, "reserve-egress": true, "release-egress": true, "recover-egress": true,
	"prepare-monitored-route": true, "rebuild-route-once": true,
	"serve-socks": true, "serve-route-socks": true, "serve-endpoint": true,
	"with-runtime-maintenance": true, "resume-runtime-maintenance": true, "trust-ready-runtime": true,
}

func main() {
	d := deps{
		openKeys:        keystore.Open,
		newRuntime:      labruntime.New,
		now:             time.Now,
		stdout:          os.Stdout,
		stdin:           os.Stdin,
		reservationRoot: defaultReservationRoot,
	}

	if err := run(os.Args[1:], d); err != nil {
		fmt.Fprintln(os.Stderr, "controller-lab:", err)
		os.Exit(1)
	}
}

type session struct {
	d        deps
	dataDir  string
	provider labruntime.RuntimeProvider
	ctx      context.Context

	expectHelper string // set during a recovery: the helper epoch that prepared the faulted hold
}

func run(argv []string, d deps) error {
	reportBrokenStdout()

	flags := flag.NewFlagSet("egresslab-controller-lab", flag.ContinueOnError)
	kind := flags.String("runtime", "auto", "network runtime: auto, wsl, lima, native or remote")
	distro := flags.String("wsl-distro", "", "WSL distribution (required to trust a WSL runtime)")
	instance := flags.String("lima-instance", "", "Lima instance (default: egresslab)")
	approve := flags.Bool("approve", false, "approve a lab, tunnel, runtime or reservation mutation")
	retryEvidence := flags.Bool("retry-evidence", false, "reserve-egress: retry when fresh probe evidence is unavailable")
	prepareRoute := flags.Bool("prepare-route", false, "reserve-egress: prepare a monitored double-hop lease without activating traffic")
	recover := flags.Bool("recover", false, "serve-endpoint: replace a faulted route automatically, as approved here")
	recoverIP := flags.String("recover-ip", "same", "serve-endpoint -recover: accept only the same address (same) or any")
	recoverAttempts := flags.Int("recover-attempts", 3, "serve-endpoint -recover: automatic attempts for this process")
	recoverWindow := flags.Duration("recover-window", 0,
		"serve-endpoint -recover: count only the attempts of the last window (1h to 168h); default: the whole process")

	if err := flags.Parse(argv); err != nil {
		return err
	}

	args := flags.Args()
	if len(args) == 0 {
		return usageError()
	}
	if *retryEvidence && args[0] != "reserve-egress" {
		return errors.New("-retry-evidence applies only to reserve-egress")
	}
	if *prepareRoute && args[0] != "reserve-egress" {
		return errors.New("-prepare-route applies only to reserve-egress")
	}

	policy, err := recoveryPolicyFromFlags(flags, *recover, *recoverIP, *recoverAttempts, *recoverWindow, args[0])
	if err != nil {
		return err
	}

	dataDir, err := dataDirectory()
	if err != nil {
		return err
	}

	s := &session{d: d, dataDir: dataDir}

	if approvalRequired[args[0]] && !*approve {
		return fmt.Errorf("%s requires -approve", args[0])
	}

	switch args[0] {
	case "init-key", "public-key":
		if len(args) != 1 {
			return usageError()
		}
		return s.printPublicKey(args[0] == "init-key")

	case "runtimes":
		if len(args) != 1 {
			return usageError()
		}
		state, err := control.LoadRuntimeState(dataDir)
		if err != nil {
			return err
		}
		return s.print(state)

	// Local: neither reaches a runtime or the helper.
	case "init-reservations":
		if len(args) != 1 {
			return usageError()
		}
		return s.initReservations()

	case "list-reservations":
		if len(args) != 1 {
			return usageError()
		}
		return s.listReservations()

	case "with-runtime-maintenance", "resume-runtime-maintenance":
		if len(args) < 3 || !control.ValidRuntimeID(args[1]) || args[2] == "" {
			return usageError()
		}
		if args[0] == "resume-runtime-maintenance" {
			return s.resumeRuntimeMaintenance(args[1], args[2:])
		}
		return s.withRuntimeMaintenance(args[1], args[2:])

	case "maintenance-status":
		if len(args) != 1 {
			return usageError()
		}
		return s.maintenanceStatus()

	case "endpoint-credentials", "rotate-endpoint-credentials":
		if len(args) != 2 || !control.ValidEndpointID(args[1]) {
			return usageError()
		}
		return s.endpointCredentials(args[1], args[0] == "rotate-endpoint-credentials")

	case "inspect-state-compatibility":
		if len(args) != 1 {
			return usageError()
		}
		report, err := control.InspectStateCompatibility(filepath.Join(dataDir, "state.json"))
		if err != nil {
			return err
		}
		return s.print(report)
	}

	if err := checkArgs(args); err != nil {
		return err
	}

	// The runtime comes from the stored binding, never from a flag.
	if args[0] == "serve-endpoint" {
		if *kind != "auto" || *distro != "" || *instance != "" {
			return errors.New("serve-endpoint selects its runtime from the stored binding")
		}

		return s.serveEndpoint(args[1], policy)
	}

	if s.provider, err = d.newRuntime(*kind, labruntime.Options{WSLDistro: *distro, LimaInstance: *instance}); err != nil {
		return err
	}

	// Runs in the foreground until interrupted, with its own context.
	switch args[0] {
	case "serve-socks":
		return s.serveSocks(args[1], args[2])
	case "serve-route-socks":
		return s.serveRouteSocks(args[1], args[2])
	}

	// Several helper calls in a row; a ConnectTunnel alone may take up to 135 s with its rollback.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	s.ctx = ctx

	var result any

	switch args[0] {
	case "runtime-status":
		result, err = s.runtimeStatus()
	case "helper-info":
		result, err = s.provider.Transport().HelperInfo(ctx)
	case "list-labs":
		var labs []control.LabInfo
		labs, err = s.provider.Transport().ListLabs(ctx)
		result = struct {
			Labs []control.LabInfo `json:"labs"`
		}{append([]control.LabInfo{}, labs...)}
	case "trust-runtime":
		result, err = s.trustRuntime()
	case "verify-runtime-readiness":
		result, err = s.ops().VerifyRuntimeReadiness(args[1], readinessInterface(args[2]))
	case "trust-ready-runtime":
		result, err = s.ops().TrustReadyRuntime(args[1], readinessInterface(args[2]))
	case "verify-runtime-authorization":
		result, err = s.ops().VerifyRuntimeAuthorization(args[1], readinessInterface(args[2]))
	case "untrust-runtime":
		result, err = s.untrustRuntime(args[1])
	case "abandon-runtime":
		result, err = s.ops().AbandonRuntime(args[1])
	case "create-lab":
		result, err = s.createLab(args[1])
	case "create-route-lab":
		result, err = s.ops().CreateRouteLab(args[1])
	case "verify-lab", "delete-lab", "disconnect":
		result, err = s.existingLab(args[1], args[2], args[0])
	case "stage-info":
		result, err = s.stageInfo(args[1])
	case "route-stage-info":
		result, err = s.ops().RouteStageInfo(args[1], args[2])
	case "route-stage-config":
		if d.stdin == nil {
			return fmt.Errorf("route-stage-config requires WireGuard config on stdin")
		}
		config, readErr := io.ReadAll(io.LimitReader(d.stdin, control.MaxWireGuardConfigBytes+1))
		defer clear(config)
		if readErr != nil {
			return fmt.Errorf("read WireGuard config: %w", readErr)
		}
		result, err = s.ops().StageRouteConfig(args[1], args[2], config)
	case "connect-tunnel":
		result, err = s.connectTunnel(args[1], args[2], args[3])
	case "connect-route":
		result, err = s.ops().ConnectRoute(args[1], args[2], args[3], args[4])
	case "unbind-profile":
		result, err = s.unbindProfile(args[1])
	case "probe-egress":
		var observation control.LabProbeInfo
		observation, err = s.probeEgress(args[1], args[2])
		result = struct {
			control.LabProbeInfo
			NetworkReady bool `json:"network_ready"`
		}{LabProbeInfo: observation}
	case "multi-probe-policy":
		result, err = s.provider.Transport().MultiProbePolicy(ctx)
	case "multi-probe-target":
		result, err = s.provider.Transport().MultiProbeTarget(ctx, args[1], args[2])
	case "probe-egress-multi":
		var observation control.LabMultiProbeInfo
		observation, err = s.probeEgressMulti(args[1], args[2])
		result = struct {
			control.LabMultiProbeInfo
			NetworkReady bool `json:"network_ready"`
		}{LabMultiProbeInfo: observation}
	case "reserve-egress":
		result, err = s.reserveEgress(args[1], args[2], *retryEvidence, *prepareRoute)
	case "prepare-monitored-route":
		result, err = s.ops().PrepareMonitoredRoute(args[1], args[2])
	case "route-monitor-status":
		result, err = s.ops().ReadRouteMonitorStatus(args[1])
	case "rebuild-route-once":
		result, err = s.ops().RebuildRouteOnce(args[1], args[2], args[3])
	case "release-egress", "recover-egress":
		result, err = s.releaseEgress(args[1], args[0] == "recover-egress")
	}

	if err != nil {
		return err
	}

	// The hold, or its release, is durable before the receipt is written; a lost receipt must not
	// read as a refusal, and nothing is rolled back.
	if err := s.print(result); err != nil {
		switch args[0] {
		case "reserve-egress", "prepare-monitored-route", "rebuild-route-once":
			return labruntime.Errorf(labruntime.CodeStateUncertain,
				"reservation committed but its receipt was not written; run list-reservations: "+err.Error())
		case "release-egress", "recover-egress":
			return labruntime.Errorf(labruntime.CodeStateUncertain,
				"release committed but its receipt was not written; run list-reservations: "+err.Error())
		}

		return err
	}

	return nil
}

func recoveryPolicyFromFlags(flags *flag.FlagSet, enabled bool, ip string, attempts int, window time.Duration,
	command string) (recoveryPolicy, error) {
	tuned := false

	given, windowGiven := false, false

	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "recover":
			given = true
		case "recover-window":
			tuned, windowGiven = true, true
		case "recover-ip", "recover-attempts":
			tuned = true
		}
	})

	switch {
	case (given || tuned) && command != "serve-endpoint":
		return recoveryPolicy{}, errors.New("-recover applies to serve-endpoint only")
	case tuned && !enabled:
		return recoveryPolicy{}, errors.New("-recover-ip, -recover-attempts and -recover-window need -recover")
	case ip != "same" && ip != "any":
		return recoveryPolicy{}, errors.New("-recover-ip must be same or any")
	case attempts < 1 || attempts > recoveryMaxAttempts:
		return recoveryPolicy{}, fmt.Errorf("-recover-attempts must be 1 to %d", recoveryMaxAttempts)
	case (windowGiven || window != 0) && (window < recoveryMinWindow || window > recoveryMaxWindow):
		return recoveryPolicy{}, fmt.Errorf("-recover-window must be %s to %s", recoveryMinWindow, recoveryMaxWindow)
	}

	return recoveryPolicy{enabled: enabled, sameIP: ip == "same", attempts: attempts, window: window}, nil
}

func checkArgs(args []string) error {
	switch args[0] {
	case "runtime-status", "helper-info", "list-labs", "trust-runtime", "multi-probe-policy":
		if len(args) == 1 {
			return nil
		}
	case "create-lab", "create-route-lab", "unbind-profile", "stage-info":
		if len(args) == 2 && control.ValidProfileID(args[1]) {
			return nil
		}
	case "untrust-runtime", "abandon-runtime":
		if len(args) == 2 && control.ValidRuntimeID(args[1]) {
			return nil
		}
	case "verify-runtime-readiness", "trust-ready-runtime", "verify-runtime-authorization":
		if len(args) == 3 && control.ValidRuntimeID(args[1]) && labops.ValidReadinessInterface(readinessInterface(args[2])) {
			return nil
		}
	case "verify-lab", "delete-lab", "disconnect", "probe-egress", "probe-egress-multi", "multi-probe-target",
		"reserve-egress", "prepare-monitored-route":
		if len(args) == 3 && control.ValidProfileID(args[1]) && control.ValidLabNamespace(args[2]) {
			return nil
		}
	case "release-egress", "recover-egress", "route-monitor-status":
		if len(args) == 2 && control.ValidReservationID(args[1]) {
			return nil
		}
	case "rebuild-route-once":
		if len(args) == 4 && control.ValidReservationID(args[1]) && control.ValidStageID(args[2]) &&
			control.ValidStageID(args[3]) && args[2] != args[3] {
			return nil
		}
	case "serve-socks", "serve-route-socks":
		if len(args) == 3 && control.ValidReservationID(args[1]) && validSocksPort(args[2]) {
			return nil
		}
	case "serve-endpoint":
		if len(args) == 2 && control.ValidEndpointID(args[1]) {
			return nil
		}
	case "connect-tunnel":
		if len(args) == 4 && control.ValidProfileID(args[1]) && control.ValidLabNamespace(args[2]) && control.ValidStageID(args[3]) {
			return nil
		}
	case "route-stage-info", "route-stage-config":
		if len(args) == 3 && control.ValidProfileID(args[1]) && control.ValidRouteStageRole(args[2]) {
			return nil
		}
	case "connect-route":
		if len(args) == 5 && control.ValidProfileID(args[1]) && control.ValidLabNamespace(args[2]) &&
			control.ValidStageID(args[3]) && control.ValidStageID(args[4]) && args[3] != args[4] {
			return nil
		}
	}

	return usageError()
}

// readinessInterface reads a canonical decimal level; anything else is 0, which no check accepts.
func readinessInterface(raw string) int {
	level, err := strconv.Atoi(raw)
	if err != nil || strconv.Itoa(level) != raw {
		return 0
	}

	return level
}

func (s *session) print(value any) error {
	encoder := json.NewEncoder(s.d.stdout)
	encoder.SetIndent("", "  ")

	return encoder.Encode(value)
}

func (s *session) printPublicKey(initialize bool) error {
	keys, err := s.d.openKeys(s.dataDir)
	if err != nil {
		return err
	}

	if initialize {
		if err := keys.Initialize(); err != nil {
			return err
		}
	}

	public, err := keys.PublicKey()
	if err != nil {
		return err
	}

	_, err = fmt.Fprintln(s.d.stdout, hex.EncodeToString(public))

	return err
}

// Built per call: a recovery step copies the session with its own context.
func (s *session) ops() *labops.Session {
	return &labops.Session{
		Deps:            labops.Deps{OpenKeys: s.d.openKeys, Now: s.d.now, ReservationRoot: s.d.reservationRoot},
		DataDir:         s.dataDir,
		Provider:        s.provider,
		Ctx:             s.ctx,
		ExpectHelper:    s.expectHelper,
		BindingWait:     bindingWait,
		LongBindingWait: longBindingWait,
		LeaseBusyWait:   recoveryBusyWait,
		LeaseBusyGap:    recoveryBusyGap,
	}
}

// Tests shorten these.
var (
	bindingWait     = labops.DefaultBindingWait
	longBindingWait = labops.DefaultLongBindingWait
)

func (s *session) runtimeStatus() (any, error) { return s.ops().RuntimeStatus() }

func (s *session) trustRuntime() (control.TrustedRuntime, error) { return s.ops().TrustRuntime() }

func (s *session) untrustRuntime(id string) (any, error) { return s.ops().UntrustRuntime(id) }

func (s *session) createLab(profileID string) (control.LabInfo, error) {
	return s.ops().CreateLab(profileID)
}

func (s *session) existingLab(profileID, namespace, operation string) (control.LabInfo, error) {
	switch operation {
	case "verify-lab":
		return s.ops().VerifyLab(profileID, namespace)
	case "delete-lab":
		return s.ops().DeleteLab(profileID, namespace)
	case "disconnect":
		return s.ops().Disconnect(profileID, namespace)
	}

	return control.LabInfo{}, labruntime.Errorf(labruntime.CodeInvalidRequest, "invalid lab operation")
}

func (s *session) unbindProfile(profileID string) (any, error) {
	return s.ops().UnbindProfile(profileID)
}

func dataDirectory() (string, error) {
	root := os.Getenv("EGRESSLAB_DATA_DIR")
	if root == "" {
		config, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}

		root = filepath.Join(config, "EgressLab")
	}

	return filepath.Abs(root)
}

func defaultReservationRoot() (string, error) { return labops.DefaultReservationRoot() }

func loadProfile(dataDir, id string) (control.RoutingProfile, error) {
	return labops.LoadProfile(dataDir, id)
}

func usageError() error {
	return errors.New("usage: egresslab-controller-lab [-runtime auto|wsl|lima|native] [-wsl-distro NAME] [-lima-instance NAME] [-approve] COMMAND\n" +
		"  init-key | public-key | runtimes | runtime-status | helper-info | list-labs | multi-probe-policy\n" +
		"  init-reservations | list-reservations | inspect-state-compatibility\n" +
		"  with-runtime-maintenance RUNTIME_ID COMMAND [ARG ...] | resume-runtime-maintenance RUNTIME_ID COMMAND [ARG ...]\n" +
		"  maintenance-status\n" +
		"  trust-runtime | untrust-runtime RUNTIME_ID | abandon-runtime RUNTIME_ID | unbind-profile PROFILE_ID\n" +
		"  verify-runtime-readiness RUNTIME_ID MIN_INTERFACE | verify-runtime-authorization RUNTIME_ID MIN_INTERFACE\n" +
		"  trust-ready-runtime RUNTIME_ID MIN_INTERFACE\n" +
		"  create-lab PROFILE_ID | verify-lab PROFILE_ID NAMESPACE | delete-lab PROFILE_ID NAMESPACE\n" +
		"  stage-info PROFILE_ID | connect-tunnel PROFILE_ID NAMESPACE STAGE_ID | disconnect PROFILE_ID NAMESPACE\n" +
		"  route-stage-info PROFILE_ID entry|exit | route-stage-config PROFILE_ID entry|exit < config.conf\n" +
		"  create-route-lab PROFILE_ID | connect-route PROFILE_ID NAMESPACE ENTRY_STAGE_ID EXIT_STAGE_ID\n" +
		"  probe-egress PROFILE_ID NAMESPACE | probe-egress-multi PROFILE_ID NAMESPACE\n" +
		"  multi-probe-target PROFILE_ID NAMESPACE | [-retry-evidence] [-prepare-route] reserve-egress PROFILE_ID NAMESPACE\n" +
		"  prepare-monitored-route PROFILE_ID NAMESPACE | route-monitor-status RESERVATION_ID\n" +
		"  rebuild-route-once RESERVATION_ID ENTRY_STAGE_ID EXIT_STAGE_ID\n" +
		"  release-egress RESERVATION_ID | recover-egress RESERVATION_ID\n" +
		"  endpoint-credentials ENDPOINT_ID | rotate-endpoint-credentials ENDPOINT_ID\n" +
		"  serve-socks RESERVATION_ID PORT (127.0.0.1 only, foreground)\n" +
		"  serve-route-socks RESERVATION_ID PORT (experimental Double-hop, 127.0.0.1 only)\n" +
		"  serve-endpoint ENDPOINT_ID (its runtime and reservation from the stored configuration)\n" +
		"    with -recover [-recover-ip same|any] [-recover-attempts N] [-recover-window D]: replace a faulted\n" +
		"    route automatically; one -recover process per profile")
}
