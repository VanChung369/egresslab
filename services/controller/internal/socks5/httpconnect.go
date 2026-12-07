package socks5

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxHTTPConnectHead = 16 * 1024

var (
	errHTTPConnectDenied = errors.New("HTTP CONNECT authentication denied")
	errHTTPConnectHead   = errors.New("invalid HTTP CONNECT request")
	errHTTPConnectGone   = errors.New("the client left before its request")
)

// ServeHTTPConnect serves one CONNECT and closes client. Any other method (an absolute-form request
// to forward, say), IPv6 literals and a request with content are refused. Bytes the client sends
// after its request, before the answer, reach the destination first.
func ServeHTTPConnect(ctx context.Context, client *net.TCPConn, username, password string, dial DialFunc,
	resolve ResolveFunc) error {
	return serveHTTPConnect(ctx, client, username, password, dial, resolve, false)
}

func ServeLocalHTTPConnectWithoutAuthentication(ctx context.Context, client *net.TCPConn, dial DialFunc, resolve ResolveFunc) error {
	if !loopbackClient(client) {
		_ = client.Close()
		return ErrNotAllowed
	}
	return serveHTTPConnect(ctx, client, "", "", dial, resolve, true)
}

func serveHTTPConnect(ctx context.Context, client *net.TCPConn, username, password string, dial DialFunc,
	resolve ResolveFunc, noAuthentication bool) (err error) {
	// The callback stays registered through closeClient's drain, so a cancel ends that too.
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer func() {
		closeClient(client, err)
		stop()
	}()

	started := time.Now()
	_ = client.SetDeadline(started.Add(min(authenticationTimeout, handshakeTimeout)))

	// The limit is on what is read from the client, so whatever the buffer holds past the head is
	// the client's own early data.
	head := bufio.NewReader(io.LimitReader(client, maxHTTPConnectHead))

	req, err := readConnectHead(head)
	if err != nil {
		if !errors.Is(err, errHTTPConnectGone) {
			_ = httpConnectReply(client, http.StatusBadRequest, "")
		}

		return err
	}

	// A malformed request is 400 before credentials are looked at. Framing fields are refused
	// whatever the version: HTTP/1.0 parsers ignore Transfer-Encoding, and content would be relayed
	// as tunnel data. HTTP/1.1 needs exactly one Host (RFC 9112, section 3.2), HTTP/1.0 at most one.
	hosts := req.fields["host"]

	if (req.version != "HTTP/1.1" && req.version != "HTTP/1.0") || len(req.fields["transfer-encoding"]) != 0 ||
		slices.ContainsFunc(req.fields["content-length"], func(v string) bool { return v != "0" }) ||
		len(hosts) > 1 || (req.version == "HTTP/1.1" && len(hosts) == 0) || (len(hosts) == 1 && !validHostField(hosts[0])) {
		_ = httpConnectReply(client, http.StatusBadRequest, "")
		return errHTTPConnectHead
	}

	if !noAuthentication && !validProxyAuthorization(req.fields["proxy-authorization"], username, password) {
		_ = httpConnectReply(client, http.StatusProxyAuthRequired, "Proxy-Authenticate: Basic realm=\"EgressLab\"\r\n")
		return errHTTPConnectDenied
	}
	_ = client.SetDeadline(started.Add(handshakeTimeout))

	if req.method != http.MethodConnect {
		_ = httpConnectReply(client, http.StatusMethodNotAllowed, "Allow: CONNECT\r\n")
		return errors.New("unsupported HTTP proxy method")
	}

	host, port, status := parseConnectAuthority(req.target)
	if status != 0 {
		_ = httpConnectReply(client, status, "")

		if status == http.StatusForbidden {
			return ErrNotAllowed
		}

		return errors.New("invalid HTTP CONNECT authority")
	}

	ip, err := netip.ParseAddr(host)
	if err != nil {
		if resolve == nil {
			_ = httpConnectReply(client, http.StatusForbidden, "")
			return errors.New("domain resolution unavailable")
		}

		if ip, err = resolveDomain(ctx, client, resolve, host); err != nil {
			_ = httpConnectReply(client, httpConnectFailure(err), "")
			return err
		}
	}

	target, err := dial(ctx, netip.AddrPortFrom(ip, port))
	replyAfterDial(client)

	if err != nil {
		_ = httpConnectReply(client, httpConnectFailure(err), "")
		return err
	}
	defer target.Close()

	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return err
	}

	early, _ := head.Peek(head.Buffered())

	relay(client, target, early)

	return nil
}

// requestHead's fields are keyed by lower-case name.
type requestHead struct {
	method, target, version string
	fields                  map[string][]string
}

// readConnectHead reads a request head strictly, unlike net/http's lenient reader: lines end in
// CRLF or LF, a field name is a token directly followed by its colon, and folded lines are refused,
// so that no field can hide behind a spelling another parser would read differently.
func readConnectHead(r *bufio.Reader) (requestHead, error) {
	line, err := readHeadLine(r)
	if err != nil {
		return requestHead{}, err
	}

	parts := strings.Split(line, " ")
	if len(parts) != 3 {
		return requestHead{}, errHTTPConnectHead
	}

	if !validFieldName(parts[0]) {
		return requestHead{}, errHTTPConnectHead
	}

	head := requestHead{method: parts[0], target: parts[1], version: parts[2], fields: map[string][]string{}}

	for {
		line, err := readHeadLine(r)
		switch {
		case errors.Is(err, errHTTPConnectGone):
			return requestHead{}, errHTTPConnectHead
		case err != nil:
			return requestHead{}, err
		case line == "":
			return head, nil
		}

		name, value, found := strings.Cut(line, ":")
		if !found || !validFieldName(name) || !validFieldValue(value) {
			return requestHead{}, errHTTPConnectHead
		}

		key := strings.ToLower(name)
		head.fields[key] = append(head.fields[key], strings.Trim(value, " \t"))
	}
}

// readHeadLine: a client gone before a full line, or past the head's limit, is errHTTPConnectGone
// only when it sent nothing of it.
func readHeadLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		if line == "" && errors.Is(err, io.EOF) {
			return "", errHTTPConnectGone
		}

		return "", errHTTPConnectHead
	}

	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if strings.ContainsAny(line, "\r\x00") {
		return "", errHTTPConnectHead
	}

	return line, nil
}

// validFieldName: a token (RFC 9110, section 5.6.2).
func validFieldName(name string) bool {
	if name == "" {
		return false
	}

	for _, c := range []byte(name) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0) {
			return false
		}
	}

	return true
}

// validFieldValue: visible characters, spaces, tabs and obs-text (RFC 9110, section 5.5); no other
// control character, DEL included.
func validFieldValue(value string) bool {
	for _, c := range []byte(value) {
		if c < 0x20 && c != '\t' || c == 0x7f {
			return false
		}
	}

	return true
}

// validHostField: a host of letters, digits, dots, hyphens and underscores, or a bracketed IPv6
// address, with an optional decimal port. It need not match the CONNECT's authority (clients omit a
// default port).
func validHostField(field string) bool {
	host, port := field, ""

	if strings.HasPrefix(field, "[") {
		end := strings.IndexByte(field, ']')
		if end < 0 {
			return false
		}

		if ip, err := netip.ParseAddr(field[1:end]); err != nil || !ip.Is6() {
			return false
		}

		host, port = "", field[end+1:]
		if port != "" && !strings.HasPrefix(port, ":") {
			return false
		}

		port = strings.TrimPrefix(port, ":")
	} else if before, after, found := strings.Cut(field, ":"); found {
		host, port = before, after

		if host == "" {
			return false
		}
	} else if host == "" {
		return false
	}

	for _, c := range []byte(host) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(".-_", c) >= 0) {
			return false
		}
	}

	if port == "" {
		return !strings.HasSuffix(field, ":")
	}

	_, err := strconv.ParseUint(port, 10, 16)

	return err == nil
}

// parseConnectAuthority reads the authority form host:port with a canonical decimal port. A host is
// an IPv4 address or a name of letters, digits, dots and hyphens; a bracketed IPv6 address and a
// refused port are 403, before anything is resolved, and anything else malformed is 400.
func parseConnectAuthority(target string) (host string, port uint16, status int) {
	host, rawPort, err := net.SplitHostPort(target)
	if err != nil || host == "" {
		return "", 0, http.StatusBadRequest
	}

	value, err := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || strconv.FormatUint(value, 10) != rawPort {
		return "", 0, http.StatusBadRequest
	}

	if strings.HasPrefix(target, "[") {
		if ip, err := netip.ParseAddr(host); err == nil && ip.Is6() && ip.Zone() == "" {
			return "", 0, http.StatusForbidden
		}

		return "", 0, http.StatusBadRequest
	}

	for _, c := range []byte(host) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return "", 0, http.StatusBadRequest
		}
	}

	if refusedPort(uint16(value)) {
		return "", 0, http.StatusForbidden
	}

	return host, uint16(value), 0
}

// validProxyAuthorization requires exactly one Basic credential and compares both parts in constant
// time.
func validProxyAuthorization(values []string, username, password string) bool {
	if len(values) != 1 || username == "" || password == "" {
		return false
	}

	scheme, encoded, found := strings.Cut(strings.TrimSpace(values[0]), " ")
	if !found || !strings.EqualFold(scheme, "Basic") {
		return false
	}

	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return false
	}
	defer clear(decoded)

	user, pass, found := bytes.Cut(decoded, []byte(":"))
	if !found {
		return false
	}

	validUser := subtle.ConstantTimeCompare(user, []byte(username))
	validPass := subtle.ConstantTimeCompare(pass, []byte(password))

	return validUser&validPass == 1
}

func httpConnectFailure(err error) int {
	if errors.Is(err, ErrNotAllowed) {
		return http.StatusForbidden
	}

	return http.StatusBadGateway
}

func httpConnectReply(conn net.Conn, status int, headers string) error {
	_, err := fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\n%sContent-Length: 0\r\nConnection: close\r\n\r\n",
		status, http.StatusText(status), headers)

	return err
}
