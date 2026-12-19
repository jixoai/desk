package cdp

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Errors returned by the provider. The service treats observation failures as
// "semantic unavailable" and keeps the pixel frame.
var (
	ErrUnavailable     = errors.New("cdp: browser debugging endpoint is unavailable")
	ErrNotLoopback     = errors.New("cdp: endpoint is not loopback")
	ErrNoTarget        = errors.New("cdp: no page target matches the window")
	ErrTimeout         = errors.New("cdp: observation timed out")
	ErrProtocol        = errors.New("cdp: protocol error")
	ErrPayloadTooLarge = errors.New("cdp: payload exceeds the configured limit")
	ErrNotSupported    = errors.New("cdp: action is not supported")
)

// ProtocolError is a CDP error response.
type ProtocolError struct {
	Method  string
	Code    int
	Message string
}

func (e *ProtocolError) Error() string {
	return fmt.Sprintf("cdp: %s failed (%d): %s", e.Method, e.Code, e.Message)
}

// Unwrap lets errors.Is(err, ErrProtocol) work.
func (e *ProtocolError) Unwrap() error { return ErrProtocol }

// normalizeEndpoint validates an explicit HTTP debugging endpoint and pins
// localhost to a numeric loopback address.
func normalizeEndpoint(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("%w: invalid URL: %v", ErrNotLoopback, err)
	}
	if parsed.Scheme != "http" {
		return "", fmt.Errorf("%w: endpoint must use http, got %q", ErrNotLoopback, parsed.Scheme)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("%w: endpoint must not contain userinfo", ErrNotLoopback)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("%w: endpoint must not contain a query or fragment", ErrNotLoopback)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", fmt.Errorf("%w: endpoint must be the root path", ErrNotLoopback)
	}
	port := parsed.Port()
	if port == "" {
		return "", fmt.Errorf("%w: endpoint must include an explicit port", ErrNotLoopback)
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return "", fmt.Errorf("%w: endpoint port is invalid", ErrNotLoopback)
	}
	host, err := loopbackHost(parsed.Hostname())
	if err != nil {
		return "", err
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// validateWebSocketURL accepts only ws:// URLs on loopback. Chrome/Edge return
// ws://127.0.0.1:<port>/devtools/page/<id>; anything else is rejected so a
// compromised endpoint cannot redirect the observer to the network.
func validateWebSocketURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("%w: invalid websocket URL: %v", ErrNotLoopback, err)
	}
	if parsed.Scheme != "ws" {
		return "", fmt.Errorf("%w: websocket URL must use ws, got %q", ErrNotLoopback, parsed.Scheme)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("%w: websocket URL must not contain userinfo", ErrNotLoopback)
	}
	port := parsed.Port()
	if port == "" {
		return "", fmt.Errorf("%w: websocket URL must include an explicit port", ErrNotLoopback)
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return "", fmt.Errorf("%w: websocket port is invalid", ErrNotLoopback)
	}
	host, err := loopbackHost(parsed.Hostname())
	if err != nil {
		return "", err
	}
	parsed.Host = net.JoinHostPort(host, port)
	return parsed.String(), nil
}

// validateLoopbackURL is the redirect guard: it allows any path but requires an
// http URL with a loopback host.
func validateLoopbackURL(parsed *url.URL) error {
	if parsed == nil {
		return fmt.Errorf("%w: empty URL", ErrNotLoopback)
	}
	if parsed.Scheme != "http" {
		return fmt.Errorf("%w: redirect must use http, got %q", ErrNotLoopback, parsed.Scheme)
	}
	if parsed.User != nil {
		return fmt.Errorf("%w: redirect must not contain userinfo", ErrNotLoopback)
	}
	port := parsed.Port()
	if port == "" {
		return fmt.Errorf("%w: redirect must include an explicit port", ErrNotLoopback)
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return fmt.Errorf("%w: redirect port is invalid", ErrNotLoopback)
	}
	if _, err := loopbackHost(parsed.Hostname()); err != nil {
		return err
	}
	return nil
}

// loopbackHost returns a numeric loopback address. "localhost" is resolved and
// every answer must be loopback; the first address is pinned so a later DNS
// change cannot redirect the request.
func loopbackHost(raw string) (string, error) {
	host := strings.ToLower(strings.TrimSpace(raw))
	if host == "" {
		return "", fmt.Errorf("%w: endpoint host is empty", ErrNotLoopback)
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return "", fmt.Errorf("%w: %s is not a loopback address", ErrNotLoopback, host)
		}
		return ip.String(), nil
	}
	if host != "localhost" {
		return "", fmt.Errorf("%w: %s is not loopback", ErrNotLoopback, host)
	}
	addresses, err := net.LookupHost(host)
	if err != nil {
		return "", fmt.Errorf("%w: cannot resolve localhost: %v", ErrNotLoopback, err)
	}
	pinned := ""
	for _, address := range addresses {
		ip := net.ParseIP(address)
		if ip == nil || !ip.IsLoopback() {
			return "", fmt.Errorf("%w: localhost resolves to a non-loopback address %s", ErrNotLoopback, address)
		}
		if pinned == "" || (ip.To4() != nil && net.ParseIP(pinned).To4() == nil) {
			pinned = ip.String()
		}
	}
	if pinned == "" {
		return "", fmt.Errorf("%w: localhost did not resolve to a loopback address", ErrNotLoopback)
	}
	return pinned, nil
}
