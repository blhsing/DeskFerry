package tunnel

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"deskferry/internal/buildinfo"

	"nhooyr.io/websocket"
)

type dnsFallbackDialer struct {
	mu     sync.RWMutex
	cache  map[string][]net.IPAddr
	lookup func(context.Context, string) ([]net.IPAddr, error)
	dial   func(context.Context, string, string) (net.Conn, error)
}

var resilientDNSDialer = newDNSFallbackDialer()

const (
	webSocketFallbackProbeTimeout = 4 * time.Second
	httpStreamFallbackReserve     = 2 * time.Second
	httpStreamPreferredDialLimit  = 6 * time.Second
	directResumeWebSocketProbe    = 2 * time.Second
)

var (
	httpStreamPreferredProxies     sync.Map
	proxyCONNECTUnsupportedStore   sync.Map
	proxyCONNECTRejectedCandidates sync.Map
)

var (
	ErrProxyAuthentication      = errors.New("proxy authentication failed")
	ErrProxyCONNECTRejected     = errors.New("proxy CONNECT rejected")
	ErrWebSocketUpgradeRejected = errors.New("WebSocket upgrade rejected")
)

func newDNSFallbackDialer() *dnsFallbackDialer {
	var dialer net.Dialer
	return &dnsFallbackDialer{
		cache:  make(map[string][]net.IPAddr),
		lookup: net.DefaultResolver.LookupIPAddr,
		dial:   dialer.DialContext,
	}
}

func (d *dnsFallbackDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || net.ParseIP(host) != nil {
		return d.dial(ctx, network, address)
	}

	addresses, lookupErr := d.lookup(ctx, host)
	if lookupErr == nil && len(addresses) == 0 {
		lookupErr = fmt.Errorf("resolver returned no addresses")
	}
	if lookupErr == nil && len(addresses) > 0 {
		d.mu.Lock()
		d.cache[host] = append([]net.IPAddr(nil), addresses...)
		d.mu.Unlock()
	} else {
		d.mu.RLock()
		addresses = append([]net.IPAddr(nil), d.cache[host]...)
		d.mu.RUnlock()
		if len(addresses) == 0 {
			return nil, fmt.Errorf("resolve %s: %w", host, lookupErr)
		}
	}

	var dialErr error
	for _, candidate := range addresses {
		if network == "tcp4" && candidate.IP.To4() == nil {
			continue
		}
		if network == "tcp6" && candidate.IP.To4() != nil {
			continue
		}
		conn, err := d.dial(ctx, network, net.JoinHostPort(candidate.String(), port))
		if err == nil {
			return conn, nil
		}
		dialErr = err
	}
	if dialErr == nil {
		dialErr = fmt.Errorf("no %s address available", network)
	}
	if lookupErr != nil {
		return nil, fmt.Errorf("dial %s using cached DNS after %v: %w", address, lookupErr, dialErr)
	}
	return nil, fmt.Errorf("dial %s: %w", address, dialErr)
}

const (
	RoleProbe         = "probe"
	RoleHomeAgent     = "home-agent"
	RoleResume        = "resume"
	RoleDiagnosticLog = "diagnostic-log"
	RoleDashboard     = "dashboard"

	webSocketStartMessage  = "start"
	webSocketResumeMessage = "resume"

	HeaderResumable    = "X-DeskFerry-Resumable"
	HeaderSessionID    = "X-DeskFerry-Session"
	HeaderSessionSide  = "X-DeskFerry-Session-Side"
	HeaderRoomProof    = "X-DeskFerry-Room-Proof"
	HeaderService      = "X-DeskFerry-Service"
	HeaderLogComponent = "X-DeskFerry-Log-Component"
	HeaderLogInstance  = "X-DeskFerry-Log-Instance"

	ServiceRDP    = "rdp"
	ServiceWinRM  = "winrm"
	ServiceSMB    = "smb"
	ServiceScreen = "screen"
	// ServiceClipboard carries clipboard sync for a live screen session on a
	// connection of its own, so large copies never hold up the screen.
	ServiceClipboard = "clipboard"

	// Resumable data messages contain a 64 KiB payload plus framing. Keep a
	// bounded amount of headroom above that protocol maximum.
	webSocketReadLimit = 1 << 20
)

// RoomPasswordProof derives the credential presented to a relay. The password
// itself is never placed in a relay URL, HTTP header, or diagnostic log.
func RoomPasswordProof(relayAddr, token, password string) string {
	if password == "" {
		return ""
	}
	room := strings.ToLower(strings.TrimSpace(RelayRoomToken(relayAddr, token)))
	sum := sha256.Sum256([]byte("DeskFerry room credential v1\x00" + room + "\x00" + password))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func AddRoomPasswordHeader(headers http.Header, relayAddr, token, password string) {
	if proof := RoomPasswordProof(relayAddr, token, password); proof != "" {
		headers.Set(HeaderRoomProof, proof)
	}
}

func AddServiceHeader(headers http.Header, service string) {
	service = strings.ToLower(strings.TrimSpace(service))
	if service == "" {
		service = ServiceRDP
	}
	headers.Set(HeaderService, service)
}

func IsWebSocketRelay(relayAddr string) bool {
	scheme := relayScheme(relayAddr)
	return scheme == "http" || scheme == "https" || scheme == "ws" || scheme == "wss"
}

func WebSocketEndpoint(relayAddr string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(relayAddr))
	if err != nil {
		return "", fmt.Errorf("parse relay URL: %w", err)
	}
	if u.Host == "" {
		return "", fmt.Errorf("relay URL must include a host")
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", fmt.Errorf("unsupported relay URL scheme %q", u.Scheme)
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/relay/ws"
	} else if !strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/ws") && !strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/dashboard") {
		u.Path = strings.TrimRight(u.Path, "/") + "/ws"
	}
	return u.String(), nil
}

func HostFromRelayAddress(relayAddr string) string {
	if IsWebSocketRelay(relayAddr) {
		u, err := url.Parse(strings.TrimSpace(relayAddr))
		if err == nil {
			return u.Hostname()
		}
	}
	host, _, err := net.SplitHostPort(relayAddr)
	if err != nil {
		return relayAddr
	}
	return host
}

func RelayRoomToken(relayAddr, configuredToken string) string {
	if token := strings.TrimSpace(configuredToken); token != "" {
		return token
	}
	u, err := url.Parse(strings.TrimSpace(relayAddr))
	if err == nil {
		if room := RoomFromRelayPath(u.Path); room != "" {
			return room
		}
		if token := strings.TrimSpace(u.Query().Get("room")); token != "" {
			return token
		}
		if token := strings.TrimSpace(u.Query().Get("token")); token != "" {
			return token
		}
	}
	return "default"
}

func RoomFromRelayPath(path string) string {
	path = strings.Trim(path, "/")
	if path == "" {
		return ""
	}
	parts := strings.Split(path, "/")
	if len(parts) < 2 || parts[0] != "relay" {
		return ""
	}
	if parts[1] == "ws" || parts[1] == "status" || parts[1] == "health" || parts[1] == "dashboard" {
		return ""
	}
	return parts[1]
}

// RelayServiceBaseURL returns the relay service URL without a named room.
// It accepts both the new base-URL form and legacy room URLs.
func RelayServiceBaseURL(relayAddr string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(relayAddr))
	if err != nil {
		return "", fmt.Errorf("parse relay URL: %w", err)
	}
	if u.Host == "" {
		return "", fmt.Errorf("relay URL must include a host")
	}
	switch strings.ToLower(u.Scheme) {
	case "ws":
		u.Scheme = "http"
	case "wss":
		u.Scheme = "https"
	case "http", "https":
	default:
		return "", fmt.Errorf("unsupported relay URL scheme %q", u.Scheme)
	}
	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(path, "/ws") {
		path = strings.TrimSuffix(path, "/ws")
	}
	if room := RoomFromRelayPath(path); room != "" {
		path = strings.TrimSuffix(path, "/"+room)
	}
	if path == "" || path == "/" {
		path = "/relay"
	}
	u.Path = path
	query := u.Query()
	query.Del("room")
	query.Del("token")
	u.RawQuery = query.Encode()
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// RelayRoomURL combines a relay service base URL with a profile room name.
func RelayRoomURL(baseURL, room string) (string, error) {
	base, err := RelayServiceBaseURL(baseURL)
	if err != nil {
		return "", err
	}
	room = strings.TrimSpace(room)
	if room == "" {
		return "", fmt.Errorf("room name is required")
	}
	if strings.ContainsAny(room, "/\\?#") || room == "." || room == ".." {
		return "", fmt.Errorf("room name must not contain URL separators")
	}
	u, _ := url.Parse(base)
	u.Path = strings.TrimRight(u.Path, "/") + "/" + url.PathEscape(room)
	return u.String(), nil
}

// SplitRelayRoomURLs migrates legacy room URLs into service bases plus one
// common room name.
func SplitRelayRoomURLs(relayAddrs []string) ([]string, string, error) {
	bases := make([]string, 0, len(relayAddrs))
	room := ""
	for _, relayAddr := range relayAddrs {
		path := ""
		if parsed, err := url.Parse(strings.TrimSpace(relayAddr)); err == nil {
			path = parsed.Path
		}
		currentRoom := RoomFromRelayPath(path)
		if currentRoom == "" {
			if parsed, err := url.Parse(strings.TrimSpace(relayAddr)); err == nil {
				currentRoom = strings.TrimSpace(parsed.Query().Get("room"))
				if currentRoom == "" {
					currentRoom = strings.TrimSpace(parsed.Query().Get("token"))
				}
			}
		}
		if currentRoom != "" {
			if room == "" {
				room = currentRoom
			} else if !strings.EqualFold(room, currentRoom) {
				return nil, "", fmt.Errorf("all relay URLs must use the same room name")
			}
		}
		base, err := RelayServiceBaseURL(relayAddr)
		if err != nil {
			return nil, "", err
		}
		seen := false
		for _, existing := range bases {
			if strings.EqualFold(existing, base) {
				seen = true
				break
			}
		}
		if !seen {
			bases = append(bases, base)
		}
	}
	return bases, room, nil
}

func DialWebSocketStream(ctx context.Context, relayAddr, proxySpec, role, token string) (net.Conn, error) {
	c, err := DialMessageConn(ctx, relayAddr, proxySpec, role, token)
	if err != nil {
		return nil, err
	}
	if role == RoleClient {
		if err := AwaitWebSocketStart(ctx, c); err != nil {
			CloseMessageConn(c)
			return nil, err
		}
	}
	return MessageNetConn(ctx, c), nil
}

func WebSocketNetConn(ctx context.Context, c *websocket.Conn) net.Conn {
	return websocket.NetConn(ctx, c, websocket.MessageBinary)
}

func DialWebSocket(ctx context.Context, relayAddr, proxySpec, role, token string) (*websocket.Conn, error) {
	return DialWebSocketWithHeaders(ctx, relayAddr, proxySpec, role, token, nil)
}

// DialMessageConn prefers the native WebSocket transport and falls back to a
// reconnecting HTTP POST/GET pair when an explicit or environment proxy cannot
// establish the WebSocket tunnel.
func DialMessageConn(ctx context.Context, relayAddr, proxySpec, role, token string) (MessageConn, error) {
	return DialMessageConnWithHeaders(ctx, relayAddr, proxySpec, role, token, nil)
}

func DialMessageConnWithHeaders(ctx context.Context, relayAddr, proxySpec, role, token string, extraHeaders http.Header) (MessageConn, error) {
	if ProxyHTTPStreamPreferred(proxySpec) {
		if ProxyCONNECTUnsupported(proxySpec) && relayRequiresProxyCONNECT(relayAddr) {
			return nil, fmt.Errorf("%w: proxy %s is recorded as rejecting CONNECT; HTTPS relay %s cannot be reached through it", ErrProxyCONNECTRejected, ProxySpecForLog(proxySpec), relayAddr)
		}
		streamCtx, cancel := context.WithTimeout(ctx, httpStreamPreferredDialLimit)
		stream, streamErr := DialHTTPStreamWithHeaders(streamCtx, relayAddr, proxySpec, role, token, extraHeaders)
		cancel()
		if streamErr == nil {
			if relayRequiresProxyCONNECT(relayAddr) {
				ClearProxyCONNECTUnsupported(proxySpec)
				clearProxyCONNECTRejectedCandidate(proxySpec)
			} else if proxyCONNECTRejectedCandidate(proxySpec) {
				MarkProxyCONNECTUnsupported(proxySpec)
				clearProxyCONNECTRejectedCandidate(proxySpec)
			}
			return stream, nil
		}
		if relayRequiresProxyCONNECT(relayAddr) && errors.Is(streamErr, ErrProxyCONNECTRejected) {
			markProxyCONNECTRejectedCandidate(proxySpec)
			return nil, streamErr
		}
		ClearProxyHTTPStreamPreferred(proxySpec)
		clearProxyCONNECTRejectedCandidate(proxySpec)
		if ctx.Err() != nil {
			return nil, streamErr
		}
	}

	wsCtx, cancelWS := webSocketFallbackProbeContext(ctx, proxySpec)
	ws, wsErr := DialWebSocketWithHeaders(wsCtx, relayAddr, proxySpec, role, token, extraHeaders)
	cancelWS()
	if wsErr == nil {
		ClearProxyHTTPStreamPreferred(proxySpec)
		ClearProxyCONNECTUnsupported(proxySpec)
		clearProxyCONNECTRejectedCandidate(proxySpec)
		return ws, nil
	}
	if !shouldTryHTTPStreamFallback(proxySpec, wsErr) {
		return nil, wsErr
	}
	stream, streamErr := DialHTTPStreamWithHeaders(ctx, relayAddr, proxySpec, role, token, extraHeaders)
	if streamErr != nil {
		if relayRequiresProxyCONNECT(relayAddr) && errors.Is(streamErr, ErrProxyCONNECTRejected) {
			markProxyCONNECTRejectedCandidate(proxySpec)
		}
		return nil, fmt.Errorf("websocket transport failed (%v); HTTP stream fallback failed: %w", wsErr, streamErr)
	}
	MarkProxyHTTPStreamPreferred(proxySpec)
	if relayRequiresProxyCONNECT(relayAddr) {
		ClearProxyCONNECTUnsupported(proxySpec)
		clearProxyCONNECTRejectedCandidate(proxySpec)
	} else if errors.Is(wsErr, ErrProxyCONNECTRejected) || proxyCONNECTRejectedCandidate(proxySpec) {
		// The WebSocket client deliberately uses CONNECT even for a plain-HTTP
		// relay. A rejected CONNECT followed by a successful forward-proxy
		// POST/GET exchange validates both halves of this capability.
		MarkProxyCONNECTUnsupported(proxySpec)
		clearProxyCONNECTRejectedCandidate(proxySpec)
	}
	return stream, nil
}

// DialResumeMessageConnWithHeaders gives a direct WebSocket resume a short
// head start, then tries the relay's HTTP-stream transport. A half-open
// WebSocket handshake can otherwise consume most of an RDP client's automatic
// reconnect window even while ordinary HTTPS requests still reach the relay.
// The WebSocket attempt is cancelled before HTTP stream setup begins so the
// relay never sees competing attachments for the same resumable side.
func DialResumeMessageConnWithHeaders(ctx context.Context, relayAddr, proxySpec, token string, extraHeaders http.Header) (MessageConn, error) {
	spec := strings.TrimSpace(proxySpec)
	if !strings.EqualFold(spec, "direct") {
		return DialMessageConnWithHeaders(ctx, relayAddr, proxySpec, RoleResume, token, extraHeaders)
	}
	return dialResumeWithHTTPStreamFallback(ctx, directResumeWebSocketProbe,
		func(dialCtx context.Context) (MessageConn, error) {
			return DialWebSocketWithHeaders(dialCtx, relayAddr, proxySpec, RoleResume, token, extraHeaders)
		},
		func(dialCtx context.Context) (MessageConn, error) {
			return DialHTTPStreamWithHeaders(dialCtx, relayAddr, proxySpec, RoleResume, token, extraHeaders)
		})
}

type messageConnDialFunc func(context.Context) (MessageConn, error)

func dialResumeWithHTTPStreamFallback(ctx context.Context, webSocketProbe time.Duration, dialWebSocket, dialHTTPStream messageConnDialFunc) (MessageConn, error) {
	probeCtx, cancelProbe := context.WithTimeout(ctx, webSocketProbe)
	ws, wsErr := dialWebSocket(probeCtx)
	cancelProbe()
	if wsErr == nil {
		return ws, nil
	}
	if ctx.Err() != nil {
		return nil, wsErr
	}
	stream, streamErr := dialHTTPStream(ctx)
	if streamErr != nil {
		return nil, fmt.Errorf("websocket resume probe failed (%v); HTTP stream resume failed: %w", wsErr, streamErr)
	}
	return stream, nil
}

func webSocketFallbackProbeContext(ctx context.Context, proxySpec string) (context.Context, context.CancelFunc) {
	spec := strings.TrimSpace(proxySpec)
	if spec == "" || strings.EqualFold(spec, "direct") {
		return context.WithCancel(ctx)
	}
	budget := webSocketFallbackProbeTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return context.WithCancel(ctx)
		}
		if remaining <= webSocketFallbackProbeTimeout+httpStreamFallbackReserve {
			budget = remaining / 2
		} else if available := remaining - httpStreamFallbackReserve; available < budget {
			budget = available
		}
	}
	if budget <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, budget)
}

func relayRequiresProxyCONNECT(relayAddr string) bool {
	parsed, err := url.Parse(strings.TrimSpace(relayAddr))
	if err != nil {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https", "wss":
		return true
	default:
		return false
	}
}

// MarkProxyHTTPStreamPreferred records that an explicit proxy has demonstrated
// a working POST/GET path after failing WebSocket setup. This does not imply
// that the proxy rejects CONNECT; HTTPS POST/GET may still work through an
// authenticated CONNECT tunnel.
func MarkProxyHTTPStreamPreferred(proxySpec string) {
	if key, ok := proxyCapabilityKey(proxySpec); ok {
		httpStreamPreferredProxies.Store(key, struct{}{})
	}
}

func ClearProxyHTTPStreamPreferred(proxySpec string) {
	if key, ok := proxyCapabilityKey(proxySpec); ok {
		httpStreamPreferredProxies.Delete(key)
	}
}

func ProxyHTTPStreamPreferred(proxySpec string) bool {
	key, ok := proxyCapabilityKey(proxySpec)
	if !ok {
		return false
	}
	_, ok = httpStreamPreferredProxies.Load(key)
	return ok
}

func ProxyHTTPStreamPreferredKeys() []string {
	return proxyCapabilityKeys(&httpStreamPreferredProxies)
}

func MarkProxyCONNECTUnsupported(proxySpec string) {
	if key, ok := proxyCapabilityKey(proxySpec); ok {
		proxyCONNECTUnsupportedStore.Store(key, struct{}{})
	}
}

func ClearProxyCONNECTUnsupported(proxySpec string) {
	if key, ok := proxyCapabilityKey(proxySpec); ok {
		proxyCONNECTUnsupportedStore.Delete(key)
	}
}

func ProxyCONNECTUnsupported(proxySpec string) bool {
	key, ok := proxyCapabilityKey(proxySpec)
	if !ok {
		return false
	}
	_, ok = proxyCONNECTUnsupportedStore.Load(key)
	return ok
}

func ProxyCONNECTUnsupportedKeys() []string {
	return proxyCapabilityKeys(&proxyCONNECTUnsupportedStore)
}

func markProxyCONNECTRejectedCandidate(proxySpec string) {
	if key, ok := proxyCapabilityKey(proxySpec); ok {
		proxyCONNECTRejectedCandidates.Store(key, struct{}{})
	}
}

func clearProxyCONNECTRejectedCandidate(proxySpec string) {
	if key, ok := proxyCapabilityKey(proxySpec); ok {
		proxyCONNECTRejectedCandidates.Delete(key)
	}
}

func proxyCONNECTRejectedCandidate(proxySpec string) bool {
	key, ok := proxyCapabilityKey(proxySpec)
	if !ok {
		return false
	}
	_, ok = proxyCONNECTRejectedCandidates.Load(key)
	return ok
}

func proxyCapabilityKeys(store *sync.Map) []string {
	keys := make([]string, 0)
	store.Range(func(key, _ any) bool {
		if value, ok := key.(string); ok {
			keys = append(keys, value)
		}
		return true
	})
	return keys
}

func TransportFailureResult(err error) string {
	switch {
	case errors.Is(err, ErrProxyAuthentication):
		return "proxy-authentication-failure"
	case errors.Is(err, ErrProxyCONNECTRejected):
		return "proxy-connect-rejected"
	case errors.Is(err, ErrWebSocketUpgradeRejected):
		return "websocket-upgrade-rejected"
	default:
		return "transport-failure"
	}
}

func proxyCapabilityKey(proxySpec string) (string, bool) {
	spec := strings.TrimSpace(proxySpec)
	if spec == "" || strings.EqualFold(spec, "direct") || strings.EqualFold(spec, "env") || strings.EqualFold(spec, "auto") {
		return "", false
	}
	parsed, err := url.Parse(spec)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	return scheme + "://" + strings.ToLower(parsed.Host), true
}

func shouldTryHTTPStreamFallback(proxySpec string, err error) bool {
	spec := strings.TrimSpace(proxySpec)
	if err == nil || spec == "" || strings.EqualFold(spec, "direct") {
		return false
	}
	if errors.Is(err, ErrWebSocketUpgradeRejected) || errors.Is(err, ErrProxyCONNECTRejected) || errors.Is(err, ErrProxyAuthentication) {
		return true
	}
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "http 401") || strings.Contains(text, "http 403") && !strings.Contains(text, "proxy") {
		return false
	}
	return strings.Contains(text, "proxy connect") ||
		strings.Contains(text, "websocket dial failed") ||
		strings.Contains(text, "status code 101")
}

func DialWebSocketWithHeaders(ctx context.Context, relayAddr, proxySpec, role, token string, extraHeaders http.Header) (*websocket.Conn, error) {
	if err := validateWebSocketRole(role); err != nil {
		return nil, err
	}
	token = RelayRoomToken(relayAddr, token)
	endpoint, err := WebSocketEndpoint(relayAddr)
	if err != nil {
		return nil, err
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	header.Set("X-DeskFerry-Role", role)
	header.Set("X-TunnelDesktop-Role", role)
	header.Set("User-Agent", "DeskFerry/"+buildinfo.Version)
	for name, values := range extraHeaders {
		for _, value := range values {
			if strings.TrimSpace(value) != "" {
				header.Add(name, value)
			}
		}
	}
	c, resp, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPClient:      webSocketHTTPClient(relayAddr, proxySpec),
		HTTPHeader:      header,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("%w: HTTP %s", ErrWebSocketUpgradeRejected, resp.Status)
		}
		return nil, fmt.Errorf("websocket dial failed: %w", err)
	}
	c.SetReadLimit(webSocketReadLimit)
	return c, nil
}

func AwaitWebSocketStart(ctx context.Context, c MessageConn) error {
	_, err := AwaitWebSocketStartSession(ctx, c)
	return err
}

// AwaitWebSocketStartSession waits for relay pairing and returns the optional
// resumable session identifier negotiated by upgraded peers.
func AwaitWebSocketStartSession(ctx context.Context, c MessageConn) (string, error) {
	return awaitWebSocketControl(ctx, c, webSocketStartMessage)
}

func AwaitWebSocketResume(ctx context.Context, c MessageConn, sessionID string) error {
	got, err := awaitWebSocketControl(ctx, c, webSocketResumeMessage)
	if err != nil {
		return err
	}
	if got != sessionID {
		return fmt.Errorf("relay resumed unexpected session %q", got)
	}
	return nil
}

func awaitWebSocketControl(ctx context.Context, c MessageConn, command string) (string, error) {
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	for {
		typ, data, err := c.Read(readCtx)
		if err != nil {
			return "", fmt.Errorf("wait for relay %s: %w", command, err)
		}
		if typ != websocket.MessageText {
			continue
		}
		fields := strings.Fields(string(data))
		if len(fields) > 0 && fields[0] == command {
			if len(fields) > 1 {
				return fields[1], nil
			}
			return "", nil
		}
	}
}

func CloseWebSocket(c *websocket.Conn) {
	if c == nil {
		return
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
}

func CloseMessageConn(c MessageConn) {
	if c == nil {
		return
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
}

func webSocketHTTPClient(relayAddr, proxySpec string) *http.Client {
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			ServerName: HostFromRelayAddress(relayAddr),
		},
		DialContext: resilientDNSDialer.DialContext,
	}
	if endpoint, err := WebSocketEndpoint(relayAddr); err == nil {
		if endpointURL, err := url.Parse(endpoint); err == nil {
			proxyURL, err := webSocketProxyURL(endpointURL.Host, proxySpec)
			if err == nil && proxyURL != nil {
				transport.DialContext = proxyConnectDialContext(proxyURL)
				return &http.Client{Transport: transport}
			}
		}
	}
	transport.Proxy = proxyFunc(relayAddr, proxySpec)
	return &http.Client{Transport: transport}
}

func webSocketProxyURL(targetAddr, proxySpec string) (*url.URL, error) {
	spec := strings.TrimSpace(proxySpec)
	if spec == "" || strings.EqualFold(spec, "direct") {
		return nil, nil
	}
	if strings.EqualFold(spec, "env") || strings.EqualFold(spec, "auto") {
		return resolveProxyURL(targetAddr, spec)
	}
	return resolveProxyURL(targetAddr, spec)
}

func proxyConnectDialContext(proxyURL *url.URL) func(context.Context, string, string) (net.Conn, error) {
	return proxyConnectDialContextWithAuth(proxyURL, newIntegratedProxyAuthenticator)
}

type integratedProxyAuthenticator interface {
	Scheme() string
	InitialToken() []byte
	NextToken([]byte) ([]byte, error)
	Close() error
}

type integratedProxyAuthFactory func() (integratedProxyAuthenticator, error)

func proxyConnectDialContextWithAuth(proxyURL *url.URL, authFactory integratedProxyAuthFactory) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := resilientDNSDialer.DialContext(ctx, network, canonicalProxyAddr(proxyURL))
		if err != nil {
			return nil, err
		}
		if proxyURL.Scheme == "https" {
			tlsConn := tls.Client(conn, &tls.Config{
				MinVersion: tls.VersionTLS12,
				ServerName: proxyURL.Hostname(),
			})
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				conn.Close()
				return nil, fmt.Errorf("TLS handshake with proxy %s failed: %w", proxyURLForLog(proxyURL), err)
			}
			conn = tlsConn
		}

		var auth integratedProxyAuthenticator
		var authorization string
		if proxyURL.User == nil && authFactory != nil {
			auth, err = authFactory()
			if err != nil {
				conn.Close()
				return nil, fmt.Errorf("%w for %s: %v", ErrProxyAuthentication, proxyURLForLog(proxyURL), err)
			}
			if auth != nil {
				defer auth.Close()
				authorization = proxyAuthorization(auth.Scheme(), auth.InitialToken())
			}
		}

		reader := bufio.NewReader(conn)
		for attempt := 0; attempt < 2; attempt++ {
			if err := writeProxyConnect(conn, proxyURL, address, authorization); err != nil {
				conn.Close()
				return nil, err
			}
			resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
			if err != nil {
				conn.Close()
				return nil, fmt.Errorf("read proxy CONNECT response: %w", err)
			}
			if resp.StatusCode == http.StatusOK {
				_ = resp.Body.Close()
				return &bufferedConn{Conn: conn, reader: reader}, nil
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()

			if resp.StatusCode != http.StatusProxyAuthRequired {
				conn.Close()
				return nil, fmt.Errorf("%w: CONNECT %s via %s returned HTTP %s", ErrProxyCONNECTRejected, address, proxyURLForLog(proxyURL), resp.Status)
			}
			if auth == nil || attempt > 0 {
				conn.Close()
				return nil, fmt.Errorf("%w: CONNECT %s via %s returned HTTP %s", ErrProxyAuthentication, address, proxyURLForLog(proxyURL), resp.Status)
			}
			challenge, ok := proxyAuthenticationChallenge(resp.Header, auth.Scheme())
			if !ok {
				conn.Close()
				return nil, fmt.Errorf("%w: CONNECT %s via %s requested unsupported authentication", ErrProxyAuthentication, address, proxyURLForLog(proxyURL))
			}
			nextToken, err := auth.NextToken(challenge)
			if err != nil {
				conn.Close()
				return nil, fmt.Errorf("%w for %s with Windows credentials: %v", ErrProxyAuthentication, proxyURLForLog(proxyURL), err)
			}
			authorization = proxyAuthorization(auth.Scheme(), nextToken)
		}
		conn.Close()
		return nil, fmt.Errorf("%w: CONNECT %s via %s authentication did not complete", ErrProxyAuthentication, address, proxyURLForLog(proxyURL))
	}
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.reader.Read(p)
}

func proxyAuthorization(scheme string, token []byte) string {
	if scheme == "" || len(token) == 0 {
		return ""
	}
	return scheme + " " + base64.StdEncoding.EncodeToString(token)
}

func proxyAuthenticationChallenge(header http.Header, scheme string) ([]byte, bool) {
	for _, value := range header.Values("Proxy-Authenticate") {
		fields := strings.Fields(value)
		if len(fields) < 2 || !strings.EqualFold(fields[0], scheme) {
			continue
		}
		token, err := base64.StdEncoding.DecodeString(fields[1])
		if err == nil && len(token) > 0 {
			return token, true
		}
	}
	return nil, false
}

func writeProxyConnect(conn net.Conn, proxyURL *url.URL, address, authorization string) error {
	var builder strings.Builder
	builder.WriteString("CONNECT ")
	builder.WriteString(address)
	builder.WriteString(" HTTP/1.1\r\nHost: ")
	builder.WriteString(address)
	builder.WriteString("\r\nUser-Agent: DeskFerry/" + buildinfo.Version + "\r\nProxy-Connection: Keep-Alive\r\n")
	if authorization != "" {
		builder.WriteString("Proxy-Authorization: ")
		builder.WriteString(authorization)
		builder.WriteString("\r\n")
	} else if proxyURL.User != nil {
		username := proxyURL.User.Username()
		password, _ := proxyURL.User.Password()
		token := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
		builder.WriteString("Proxy-Authorization: Basic ")
		builder.WriteString(token)
		builder.WriteString("\r\n")
	}
	builder.WriteString("\r\n")
	_, err := conn.Write([]byte(builder.String()))
	return err
}

// ConfigureHTTPTransport routes HTTP requests through the configured proxy by
// using CONNECT tunnels. On Windows those tunnels negotiate the current
// process identity when the proxy requests NTLM authentication.
func ConfigureHTTPTransport(transport *http.Transport, proxySpec string) {
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		spec := strings.TrimSpace(proxySpec)
		if spec == "" || strings.EqualFold(spec, "direct") {
			return resilientDNSDialer.DialContext(ctx, network, address)
		}
		proxyURL, err := resolveProxyURL(address, spec)
		if err != nil {
			return nil, err
		}
		if proxyURL == nil {
			return resilientDNSDialer.DialContext(ctx, network, address)
		}
		return proxyConnectDialContext(proxyURL)(ctx, network, address)
	}
}

func canonicalProxyAddr(proxyURL *url.URL) string {
	if _, _, err := net.SplitHostPort(proxyURL.Host); err == nil {
		return proxyURL.Host
	}
	switch proxyURL.Scheme {
	case "https":
		return net.JoinHostPort(proxyURL.Host, "443")
	default:
		return net.JoinHostPort(proxyURL.Host, "80")
	}
}

func proxyFunc(relayAddr, proxySpec string) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		spec := strings.TrimSpace(proxySpec)
		if spec == "" || strings.EqualFold(spec, "direct") {
			return nil, nil
		}
		if strings.EqualFold(spec, "env") || strings.EqualFold(spec, "auto") {
			return http.ProxyFromEnvironment(req)
		}
		target := req.URL.Host
		if target == "" {
			target = HostFromRelayAddress(relayAddr)
		}
		return resolveProxyURL(target, spec)
	}
}

func validateWebSocketRole(role string) error {
	switch role {
	case RoleAgent, RoleClient, RoleAgentControl, RoleAgentSession, RoleProbe, RoleHomeAgent, RoleResume, RoleDiagnosticLog, RoleDashboard:
		return nil
	default:
		return fmt.Errorf("invalid websocket role %q", role)
	}
}

func relayScheme(relayAddr string) string {
	u, err := url.Parse(strings.TrimSpace(relayAddr))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Scheme)
}
