package transport

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

var ErrChildEnvironment = errors.New("transport child environment refused")

var childBaseEnvironment = map[string]string{
	"HOME":   "/nonexistent",
	"LANG":   "C",
	"LC_ALL": "C",
}

var (
	forbiddenChildVariables = []string{
		"SSLKEYLOGFILE", "SSL_CERT_DIR",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		// glibc's list for secure mode, which setpriv, started as root, does not run in.
		"GCONV_PATH", "GETCONF_DIR", "GLIBC_TUNABLES", "HOSTALIASES", "LOCALDOMAIN", "LOCPATH",
		"NIS_PATH", "NLSPATH", "RESOLV_HOST_CONF", "RES_OPTIONS", "TMPDIR", "TZDIR",
	}
	forbiddenChildPrefixes = []string{"LD_", "RUST_", "MALLOC_", "WSTUNNEL_HTTP_PROXY"}
	childVariablePattern   = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
)

const childValueForbidden = "\x00\n"

func childVariableAllowed(key string) bool {
	if !childVariablePattern.MatchString(key) || slices.Contains(forbiddenChildVariables, key) {
		return false
	}
	if _, base := childBaseEnvironment[key]; base {
		return false
	}
	for _, prefix := range forbiddenChildPrefixes {
		if strings.HasPrefix(key, prefix) {
			return false
		}
	}
	return true
}

func childEnvironment(allowed []string, values map[string]string) ([]string, error) {
	permitted := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		if !childVariableAllowed(key) || permitted[key] {
			return nil, ErrChildEnvironment
		}
		permitted[key] = true
	}

	env := make([]string, 0, len(childBaseEnvironment)+len(values))
	for key, value := range childBaseEnvironment {
		env = append(env, key+"="+value)
	}
	for key, value := range values {
		if !permitted[key] || value == "" || strings.ContainsAny(value, childValueForbidden) {
			return nil, ErrChildEnvironment
		}
		env = append(env, key+"="+value)
	}

	slices.Sort(env)
	return env, nil
}
