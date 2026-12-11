package wstunnel

import (
	"errors"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func testClient() Client {
	return Client{
		Relay:     "relay.test",
		RelayPort: 8443,
		Listen:    netip.MustParseAddrPort("127.0.0.1:51820"),
		Target:    netip.MustParseAddrPort("10.0.0.1:51820"),
		TrustFile: "/opt/egresslab/trust/relay.pem",
		Secret:    testSecret,
	}
}

func TestClientLaunch(t *testing.T) {
	launch, err := Adapter{}.ClientLaunch(testClient())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"client", "--tls-verify-certificate", "-L",
		"udp://127.0.0.1:51820:10.0.0.1:51820?timeout_sec=0", "wss://relay.test:8443"}
	if !slices.Equal(launch.Args, want) {
		t.Fatalf("arguments %q", launch.Args)
	}
	if !slices.Equal(launch.Allowed, []string{"SSL_CERT_FILE", "WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX"}) ||
		!maps.Equal(launch.Values, map[string]string{
			"SSL_CERT_FILE": "/opt/egresslab/trust/relay.pem", "WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX": testSecret}) {
		t.Fatalf("environment %q %q", launch.Allowed, launch.Values)
	}
	for _, arg := range launch.Args {
		if strings.Contains(arg, testSecret) {
			t.Fatalf("secret in arguments: %q", launch.Args)
		}
	}

	ip := testClient()
	ip.Relay = "2001:db8::1"
	if launch, err := (Adapter{}).ClientLaunch(ip); err != nil || launch.Args[4] != "wss://[2001:db8::1]:8443" {
		t.Fatalf("IPv6 relay %q (%v)", launch.Args, err)
	}
}

func TestClientLaunchRefusals(t *testing.T) {
	for name, edit := range map[string]func(*Client){
		"no relay":           func(c *Client) { c.Relay = "" },
		"relay with user":    func(c *Client) { c.Relay = "user@relay.test" },
		"relay with path":    func(c *Client) { c.Relay = "relay.test/x" },
		"relay with port":    func(c *Client) { c.Relay = "relay.test:443" },
		"relay with query":   func(c *Client) { c.Relay = "relay.test?x" },
		"uppercase relay":    func(c *Client) { c.Relay = "Relay.Test" },
		"single label":       func(c *Client) { c.Relay = "relay" },
		"numeric name":       func(c *Client) { c.Relay = "1.2.3" },
		"zoned relay":        func(c *Client) { c.Relay = "fe80::1%eth0" },
		"unspecified relay":  func(c *Client) { c.Relay = "0.0.0.0" },
		"mapped relay":       func(c *Client) { c.Relay = "::ffff:192.0.2.1" },
		"no port":            func(c *Client) { c.RelayPort = 0 },
		"no listen":          func(c *Client) { c.Listen = netip.AddrPort{} },
		"listen port zero":   func(c *Client) { c.Listen = netip.MustParseAddrPort("127.0.0.1:0") },
		"IPv6 listen":        func(c *Client) { c.Listen = netip.MustParseAddrPort("[::1]:51820") },
		"unspecified listen": func(c *Client) { c.Listen = netip.MustParseAddrPort("0.0.0.0:51820") },
		"IPv6 target":        func(c *Client) { c.Target = netip.MustParseAddrPort("[2001:db8::1]:51820") },
		"no target":          func(c *Client) { c.Target = netip.AddrPort{} },
		"relative trust":     func(c *Client) { c.TrustFile = "trust/relay.pem" },
		"unclean trust":      func(c *Client) { c.TrustFile = "/opt/egresslab/../trust.pem" },
		"no trust":           func(c *Client) { c.TrustFile = "" },
		"no secret":          func(c *Client) { c.Secret = "" },
		"short secret":       func(c *Client) { c.Secret = testSecret[1:] },
		"secret with slash":  func(c *Client) { c.Secret = testSecret + "/x" },
		"secret with query":  func(c *Client) { c.Secret = testSecret + "?x" },
		"secret with line":   func(c *Client) { c.Secret = testSecret + "\nx" },
	} {
		c := testClient()
		edit(&c)
		if launch, err := (Adapter{}).ClientLaunch(c); !errors.Is(err, ErrClientRefused) || launch.Args != nil {
			t.Errorf("%s: accepted %q (%v)", name, launch.Args, err)
		}
	}
}

// A new field must come with a reason it cannot weaken certificate checks.
func TestClientHasNoVerificationSetting(t *testing.T) {
	var fields []string
	for field := range reflect.TypeFor[Client]().Fields() {
		fields = append(fields, field.Name)
	}
	if !slices.Equal(fields, []string{"Relay", "RelayPort", "Listen", "Target", "TrustFile", "Secret"}) {
		t.Fatalf("fields %q", fields)
	}
}
