package transport

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const testTrustVariable = "SSL_CERT_FILE"

func TestChildEnvironmentStartsFromNothing(t *testing.T) {
	for _, inherited := range []string{"SSLKEYLOGFILE", "HTTP_PROXY", "SSL_CERT_DIR", "LD_PRELOAD", "RUST_LOG", testTrustVariable} {
		t.Setenv(inherited, "/inherited")
	}

	env, err := childEnvironment(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"HOME=/nonexistent", "LANG=C", "LC_ALL=C"}
	if !slices.Equal(env, want) {
		t.Fatalf("want %q, got %q", want, env)
	}

	env, err = childEnvironment([]string{testTrustVariable}, map[string]string{testTrustVariable: "/relay/ca.pem"})
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"HOME=/nonexistent", "LANG=C", "LC_ALL=C", testTrustVariable + "=/relay/ca.pem"}
	if !slices.Equal(env, want) {
		t.Fatalf("want %q, got %q", want, env)
	}
	for _, entry := range env {
		if strings.Contains(entry, "/inherited") {
			t.Fatalf("inherited %q", entry)
		}
	}
}

func TestChildEnvironmentRefusals(t *testing.T) {
	allowed := []string{testTrustVariable}
	value := map[string]string{testTrustVariable: "/relay/ca.pem"}

	for name, tc := range map[string]struct {
		allowed []string
		values  map[string]string
	}{
		"not allowed":       {nil, value},
		"other variable":    {allowed, map[string]string{"SSL_CERT_PATH": "/x"}},
		"key logging":       {[]string{"SSLKEYLOGFILE"}, nil},
		"trust directory":   {[]string{"SSL_CERT_DIR"}, nil},
		"proxy":             {[]string{"HTTP_PROXY"}, nil},
		"https proxy":       {[]string{"HTTPS_PROXY"}, nil},
		"all proxy":         {[]string{"ALL_PROXY"}, nil},
		"no proxy":          {[]string{"NO_PROXY"}, nil},
		"lowercase proxy":   {[]string{"http_proxy"}, nil},
		"loader":            {[]string{"LD_PRELOAD"}, nil},
		"loader path":       {[]string{"LD_LIBRARY_PATH"}, nil},
		"runtime logging":   {[]string{"RUST_LOG"}, nil},
		"glibc tunables":    {[]string{"GLIBC_TUNABLES"}, nil},
		"allocator":         {[]string{"MALLOC_ARENA_MAX"}, nil},
		"locale path":       {[]string{"LOCPATH"}, nil},
		"resolver":          {[]string{"RES_OPTIONS"}, nil},
		"relay proxy login": {[]string{"WSTUNNEL_HTTP_PROXY_PASSWORD"}, nil},
		"base override":     {[]string{"HOME"}, nil},
		"locale override":   {[]string{"LC_ALL"}, nil},
		"duplicate allowed": {[]string{testTrustVariable, testTrustVariable}, nil},
		"malformed key":     {[]string{"SSL=CERT"}, nil},
		"empty key":         {[]string{""}, nil},
		"empty value":       {allowed, map[string]string{testTrustVariable: ""}},
		"NUL in value":      {allowed, map[string]string{testTrustVariable: "/a\x00b"}},
		"newline in value":  {allowed, map[string]string{testTrustVariable: "/a\nHTTP_PROXY=x"}},
	} {
		if env, err := childEnvironment(tc.allowed, tc.values); !errors.Is(err, ErrChildEnvironment) || env != nil {
			t.Errorf("%s: accepted %q (%v)", name, env, err)
		}
	}
}
