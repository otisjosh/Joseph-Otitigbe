package security

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

const (
	maxForwardedForEntries     = 32
	maxForwardedForHeaderBytes = 4096
	maxAddressTokenBytes       = 128
)

// ClientIP is an opaque canonical client identity. The zero value is unknown.
// Use IsUnknown and String rather than exposing or comparing an address value.
type ClientIP struct {
	addr netip.Addr
}

// IsUnknown reports whether the identity is the safe unknown fallback.
func (c ClientIP) IsUnknown() bool {
	return !c.addr.IsValid()
}

// String returns the canonical IP string, or "unknown" for the zero value.
func (c ClientIP) String() string {
	if c.IsUnknown() {
		return "unknown"
	}
	return c.addr.String()
}

// DirectClientIP parses a direct network address without consulting any
// forwarding header. It accepts host:port, [IPv6]:port, bracketed IPv6, and
// bare IPv4/IPv6 forms. Hostnames, zone-qualified addresses, and malformed
// values become the unknown identity.
func DirectClientIP(remoteAddr string) ClientIP {
	addr, ok := parseAddress(remoteAddr)
	if !ok {
		return ClientIP{}
	}
	return clientIPFromAddr(addr)
}

func clientIPFromAddr(addr netip.Addr) ClientIP {
	if !addr.IsValid() {
		return ClientIP{}
	}
	return ClientIP{addr: addr.Unmap()}
}

// ClientIPResolver applies one trusted-proxy policy to client identity and
// forwarded-protocol decisions.
type ClientIPResolver struct {
	trusted []netip.Prefix
}

func NewClientIPResolver(trusted []netip.Prefix) *ClientIPResolver {
	return &ClientIPResolver{trusted: append([]netip.Prefix(nil), trusted...)}
}

func (r *ClientIPResolver) isTrusted(addr netip.Addr) bool {
	if r == nil || !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range r.trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// IsTrustedPeer reports whether the immediate TCP peer is in a configured
// trusted proxy CIDR. Forwarding headers are not considered.
func (r *ClientIPResolver) IsTrustedPeer(req *http.Request) bool {
	if req == nil {
		return false
	}
	addr, ok := parseAddress(req.RemoteAddr)
	if !ok {
		return false
	}
	return r.isTrusted(addr)
}

// Resolve returns the canonical client identity for a request. Forwarding
// headers are ignored unless the immediate peer is trusted. XFF is traversed
// from right to left so attacker-controlled values to the left of the first
// valid untrusted address are not parsed.
func (r *ClientIPResolver) Resolve(req *http.Request) ClientIP {
	if req == nil {
		return ClientIP{}
	}
	peer, ok := parseAddress(req.RemoteAddr)
	if !ok {
		return ClientIP{}
	}
	if !r.isTrusted(peer) {
		return clientIPFromAddr(peer)
	}

	values := req.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return clientIPFromAddr(peer)
	}
	if forwardedForHeaderBytes(values) > maxForwardedForHeaderBytes {
		return clientIPFromAddr(peer)
	}

	entries := 0
	for valueIndex := len(values) - 1; valueIndex >= 0; valueIndex-- {
		value := values[valueIndex]
		for {
			comma := strings.LastIndexByte(value, ',')
			token := value
			if comma >= 0 {
				token = value[comma+1:]
				value = value[:comma]
			} else {
				value = ""
			}
			token = strings.TrimSpace(token)
			if token == "" || len(token) > maxAddressTokenBytes {
				return clientIPFromAddr(peer)
			}
			entries++
			if entries > maxForwardedForEntries {
				return clientIPFromAddr(peer)
			}
			addr, ok := parseAddress(token)
			if !ok {
				return clientIPFromAddr(peer)
			}
			if !r.isTrusted(addr) {
				return clientIPFromAddr(addr)
			}
			if value == "" {
				break
			}
		}
	}
	return clientIPFromAddr(peer)
}

// forwardedForHeaderBytes returns the aggregate raw size of all X-Forwarded-For
// field values, counting one separator between adjacent header fields.
func forwardedForHeaderBytes(values []string) int {
	total := 0
	for index, value := range values {
		if index > 0 {
			total++
		}
		total += len(value)
	}
	return total
}

// ForwardedProto returns the forwarded scheme only when the immediate peer is
// trusted and the proxy supplied exactly one unambiguous protocol token.
func (r *ClientIPResolver) ForwardedProto(req *http.Request) (string, bool) {
	if !r.IsTrustedPeer(req) {
		return "", false
	}
	values := req.Header.Values("X-Forwarded-Proto")
	if len(values) != 1 {
		return "", false
	}
	raw := strings.TrimSpace(values[0])
	if raw == "" || strings.ContainsAny(raw, " \t\r\n,") {
		return "", false
	}
	switch strings.ToLower(raw) {
	case "http":
		return "http", true
	case "https":
		return "https", true
	default:
		return "", false
	}
}

func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	networks := make([]netip.Prefix, 0, strings.Count(raw, ",")+1)
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, errors.New("ATLAS_TRUSTED_PROXY_CIDRS must not contain empty entries")
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, errors.New("ATLAS_TRUSTED_PROXY_CIDRS must be a comma-separated list of IP networks")
		}
		prefix, ok := normalizePrefix(prefix)
		if !ok {
			return nil, errors.New("ATLAS_TRUSTED_PROXY_CIDRS must be a comma-separated list of IP networks")
		}
		if prefix.Bits() == 0 {
			return nil, errors.New("ATLAS_TRUSTED_PROXY_CIDRS must not trust every address")
		}
		networks = append(networks, prefix)
	}
	return networks, nil
}

func normalizePrefix(prefix netip.Prefix) (netip.Prefix, bool) {
	addr := prefix.Addr()
	if addr.Is4In6() {
		bits := prefix.Bits() - 96
		if bits < 0 {
			return netip.Prefix{}, false
		}
		return netip.PrefixFrom(addr.Unmap(), bits).Masked(), true
	}
	return prefix.Masked(), true
}

func parseAddress(raw string) (netip.Addr, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxAddressTokenBytes {
		return netip.Addr{}, false
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		return canonicalAddr(addr)
	}
	if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		if addr, err := netip.ParseAddr(raw[1 : len(raw)-1]); err == nil {
			return canonicalAddr(addr)
		}
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		return netip.Addr{}, false
	}
	if port == "" {
		return netip.Addr{}, false
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 0 || portNumber > 65535 {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return canonicalAddr(addr)
}

func canonicalAddr(addr netip.Addr) (netip.Addr, bool) {
	if !addr.IsValid() || addr.Zone() != "" {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}
