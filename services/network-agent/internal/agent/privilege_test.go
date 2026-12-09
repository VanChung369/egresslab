package agent

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const unprivilegedStatus = "Name:\tegresslab-agent\n" +
	"Uid:\t1000\t1000\t1000\t1000\n" +
	"Gid:\t1000\t1000\t1000\t1000\n" +
	"CapInh:\t0000000000000000\n" +
	"CapPrm:\t0000000000000000\n" +
	"CapEff:\t0000000000000000\n" +
	"CapBnd:\t000001ffffffffff\n" +
	"CapAmb:\t0000000000000000\n" +
	"NoNewPrivs:\t0\n"

func statusWith(status, key, value string) string {
	lines := strings.Split(status, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, key+":") {
			lines[i] = key + ":\t" + value
		}
	}
	return strings.Join(lines, "\n")
}

func statusWithout(status, key string) string {
	var kept []string
	for _, line := range strings.Split(status, "\n") {
		if !strings.HasPrefix(line, key+":") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func TestCheckAgentPrivileges(t *testing.T) {
	if err := checkAgentPrivileges(unprivilegedStatus); err != nil {
		t.Fatalf("unprivileged agent refused: %v", err)
	}

	set := func(key, value string) string { return statusWith(unprivilegedStatus, key, value) }
	without := func(key string) string { return statusWithout(unprivilegedStatus, key) }

	refused := map[string]string{
		"root":             set("Uid", "0\t0\t0\t0"),
		"real UID 0":       set("Uid", "0\t1000\t1000\t1000"),
		"effective UID 0":  set("Uid", "1000\t0\t1000\t1000"),
		"saved UID 0":      set("Uid", "1000\t1000\t0\t1000"),
		"filesystem UID 0": set("Uid", "1000\t1000\t1000\t0"),
		"real GID 0":       set("Gid", "0\t1000\t1000\t1000"),
		"effective GID 0":  set("Gid", "1000\t0\t1000\t1000"),
		"saved GID 0":      set("Gid", "1000\t1000\t0\t1000"),
		"filesystem GID 0": set("Gid", "1000\t1000\t1000\t0"),
		"short Uid":        set("Uid", "1000\t1000\t1000"),
		"long Gid":         set("Gid", "1000\t1000\t1000\t1000\t1000"),
		"signed Uid":       set("Uid", "-1\t1000\t1000\t1000"),
		"missing Uid":      without("Uid"),
		"missing Gid":      without("Gid"),
		"repeated Uid":     unprivilegedStatus + "Uid:\t0\t0\t0\t0\n",
		"CAP_NET_ADMIN":    set("CapEff", "0000000000001000"),
		"CAP_NET_RAW":      set("CapEff", "0000000000002000"),
		"CAP_SYS_ADMIN":    set("CapEff", "0000000000200000"),
		"CAP_DAC_OVERRIDE": set("CapEff", "0000000000000002"),
		"CAP_SETUID":       set("CapEff", "0000000000000080"),
		"CAP_SYS_PTRACE":   set("CapEff", "0000000000080000"),
		"full set":         set("CapEff", "000001ffffffffff"),
		"permitted":        set("CapPrm", "0000000000000002"),
		"ambient":          set("CapAmb", "0000000000001000"),
		"missing CapEff":   without("CapEff"),
		"missing CapPrm":   without("CapPrm"),
		"missing CapAmb":   without("CapAmb"),
		"garbage":          set("CapPrm", "zz"),
		"empty":            "",
	}

	for name, status := range refused {
		if err := checkAgentPrivileges(status); !errors.Is(err, ErrPrivilegedAgent) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}

	for name, status := range map[string]string{
		"inheritable": set("CapInh", "0000000000001000"),
		"no bounding": set("CapBnd", "0000000000000000"),
	} {
		if err := checkAgentPrivileges(status); err != nil {
			t.Errorf("%s: refused (%v)", name, err)
		}
	}
}

func TestCheckDroppedWorkerStatus(t *testing.T) {
	dropped := statusWith(statusWith(unprivilegedStatus, "CapBnd", "0000000000000000"), "NoNewPrivs", "1")

	if err := CheckDroppedWorkerStatus(dropped); err != nil {
		t.Fatalf("dropped worker refused: %v", err)
	}

	for name, status := range map[string]string{
		"undropped":        unprivilegedStatus,
		"bounding set":     statusWith(dropped, "CapBnd", "000001ffffffffff"),
		"inheritable":      statusWith(dropped, "CapInh", "0000000000001000"),
		"effective":        statusWith(dropped, "CapEff", "0000000000001000"),
		"new privileges":   statusWith(dropped, "NoNewPrivs", "0"),
		"no NoNewPrivs":    statusWithout(dropped, "NoNewPrivs"),
		"missing ambient":  statusWithout(dropped, "CapAmb"),
		"saved UID 0":      statusWith(dropped, "Uid", "1000\t1000\t0\t1000"),
		"filesystem GID 0": statusWith(dropped, "Gid", "1000\t1000\t1000\t0"),
	} {
		if err := CheckDroppedWorkerStatus(status); !errors.Is(err, ErrPrivilegedAgent) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
}

// ip/wg/nft must not reach an HTTP handler: every route is GET and every other method is refused.
func TestAgentHTTPRoutesAreReadOnly(t *testing.T) {
	handler := newHTTPHandler(
		func() ([]NetworkInterface, error) { return nil, nil },
		nil, nil,
		func() ([]NamedNamespace, error) { return nil, nil },
	)

	paths := []string{"/health", "/system/info", "/network/interfaces", "/network/links", "/capabilities", "/network/namespaces"}

	for _, path := range paths {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			request := httptest.NewRequest(method, path, strings.NewReader("{}"))
			request.Host = "127.0.0.1:8788"

			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s returned %d", method, path, recorder.Code)
			}
		}
	}
}

var (
	routePattern      = regexp.MustCompile(`HandleFunc\("([A-Z]+) `)
	anyRoutePattern   = regexp.MustCompile(`\.Handle(Func)?\(`)
	privilegedPattern = regexp.MustCompile(
		`NetNSLabManager|LabFirewall|SealedLabBackend|ManagedTunnelBackend|VPNEgressLab|WireGuardLab|WireGuardConfigVault|SealedWireGuardStore|` +
			`EgressCandidateRegistry|LabRecovery|newSystemWGRunner|newSystemUnderlayNFT|` +
			`findSystemBinary\("(wg|nft)"\)`)
)

func TestHTTPCodeDoesNotReachPrivilegedLabCode(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	served := 0

	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}

		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		source := string(data)
		if !strings.Contains(source, "http.ResponseWriter") && !anyRoutePattern.MatchString(source) {
			continue
		}

		served++

		if match := privilegedPattern.FindString(source); match != "" {
			t.Errorf("%s serves HTTP and references privileged code (%s)", file, match)
		}

		for _, route := range routePattern.FindAllStringSubmatch(source, -1) {
			if route[1] != http.MethodGet {
				t.Errorf("%s registers a %s route", file, route[1])
			}
		}
	}

	if served == 0 {
		t.Fatal("found no HTTP-serving files; the guard is not checking anything")
	}
}
