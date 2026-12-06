// Package share parses proxy "share links" (vless://, trojan://, ss://,
// vmess://, hysteria2://, tuic://, anytls://) into a unified Server model and builds sing-box outbound objects
// from it. This lets the UI accept a pasted link or form fields instead of
// requiring hand-written sing-box JSON.
package share

// Protocol identifies the outbound type.
const (
	TypeVLESS       = "vless"
	TypeTrojan      = "trojan"
	TypeShadowsocks = "shadowsocks"
	TypeVMess       = "vmess"
	TypeHysteria2   = "hysteria2"
	TypeTUIC        = "tuic"
	TypeAnyTLS      = "anytls"
)

// SupportsMultiplex reports whether a sing-box outbound type has the
// "multiplex" field. QUIC-based ones (hysteria2, tuic) don't, and sing-box
// check rejects it there; anytls pools its own sessions and rejects the field
// too. So this is an allow-list: a protocol added here later stays without mux
// until it is listed explicitly.
func SupportsMultiplex(typ string) bool {
	switch typ {
	case TypeVLESS, TypeVMess, TypeTrojan, TypeShadowsocks:
		return true
	default:
		return false
	}
}

// ShadowTLS wraps a Shadowsocks connection in ShadowTLS v3.
type ShadowTLS struct {
	Password   string `json:"password"`
	SNI        string `json:"sni"`
	UDPOverTCP bool   `json:"udp_over_tcp,omitempty"`
}

// Server is the form and storage representation of a single proxy profile.
type Server struct {
	Name       string     `json:"name"`
	Type       string     `json:"type"`
	Server     string     `json:"server"`
	ServerPort int        `json:"server_port"`
	ShadowTLS  *ShadowTLS `json:"shadowtls,omitempty"`

	// Credentials
	UUID     string `json:"uuid,omitempty"`     // vless, vmess, tuic
	Password string `json:"password,omitempty"` // trojan, shadowsocks, hysteria2 (auth), tuic, anytls
	Method   string `json:"method,omitempty"`   // shadowsocks
	AlterID  int    `json:"alter_id,omitempty"` // vmess
	Flow     string `json:"flow,omitempty"`     // vless

	// TLS
	TLS         bool     `json:"tls,omitempty"`
	SNI         string   `json:"sni,omitempty"`
	ALPN        []string `json:"alpn,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"` // uTLS
	Insecure    bool     `json:"insecure,omitempty"`

	// REALITY
	PublicKey string `json:"public_key,omitempty"`
	ShortID   string `json:"short_id,omitempty"`

	// Transport
	Network     string `json:"network,omitempty"` // "", tcp, ws, grpc, http
	WSPath      string `json:"ws_path,omitempty"`
	WSHost      string `json:"ws_host,omitempty"`
	GRPCService string `json:"grpc_service_name,omitempty"`

	// Hysteria 2
	ServerPorts  []string `json:"server_ports,omitempty"` // port-hopping ranges, sing-box form "20000:30000"
	HopInterval  string   `json:"hop_interval,omitempty"` // e.g. "30s"
	UpMbps       int      `json:"up_mbps,omitempty"`      // 0 = BBR
	DownMbps     int      `json:"down_mbps,omitempty"`
	ObfsPassword string   `json:"obfs_password,omitempty"` // salamander obfs when set

	// TUIC v5
	CongestionControl string `json:"congestion_control,omitempty"` // cubic (default), new_reno, bbr
	UDPRelayMode      string `json:"udp_relay_mode,omitempty"`     // native (default), quic
	ZeroRTT           bool   `json:"zero_rtt_handshake,omitempty"`
	DisableSNI        bool   `json:"disable_sni,omitempty"`
}

// ToOutbound builds the profile's public outbound. Use ToOutbounds when
// assembling a config so that a wrapped profile's transport is included.
func (s *Server) ToOutbound(tag string) map[string]any {
	switch s.Type {
	case TypeVLESS:
		return s.vlessOutbound(tag)
	case TypeTrojan:
		return s.trojanOutbound(tag)
	case TypeShadowsocks:
		return s.shadowsocksOutbound(tag)
	case TypeVMess:
		return s.vmessOutbound(tag)
	case TypeHysteria2:
		return s.hysteria2Outbound(tag)
	case TypeTUIC:
		return s.tuicOutbound(tag)
	case TypeAnyTLS:
		return s.anytlsOutbound(tag)
	default:
		return nil
	}
}

func (s *Server) vlessOutbound(tag string) map[string]any {
	o := map[string]any{
		"type":        TypeVLESS,
		"tag":         tag,
		"server":      s.Server,
		"server_port": s.ServerPort,
		"uuid":        s.UUID,
	}
	if s.Flow != "" {
		o["flow"] = s.Flow
	}
	if tls := s.tlsBlock(); tls != nil {
		o["tls"] = tls
	}
	if t := s.transportBlock(); t != nil {
		o["transport"] = t
	}
	if pe := s.packetEncoding(); pe != "" {
		o["packet_encoding"] = pe
	}
	return o
}

func (s *Server) trojanOutbound(tag string) map[string]any {
	o := map[string]any{
		"type":        TypeTrojan,
		"tag":         tag,
		"server":      s.Server,
		"server_port": s.ServerPort,
		"password":    s.Password,
		// Trojan always runs over TLS, whatever the TLS flag says.
		"tls": s.fullTLSBlock(),
	}
	if t := s.transportBlock(); t != nil {
		o["transport"] = t
	}
	return o
}

func (s *Server) shadowsocksOutbound(tag string) map[string]any {
	o := map[string]any{
		"type":     TypeShadowsocks,
		"tag":      tag,
		"method":   s.Method,
		"password": s.Password,
	}
	if s.ShadowTLS == nil {
		o["server"] = s.Server
		o["server_port"] = s.ServerPort
		return o
	}
	o["detour"] = tag + "~shadowtls"
	if s.ShadowTLS.UDPOverTCP {
		o["udp_over_tcp"] = map[string]any{"enabled": true, "version": 2}
	} else {
		o["network"] = "tcp"
	}
	return o
}

// ToOutbounds links the profile and its optional transport to the preceding hop.
// The transport tag uses "~", outside the alphabet of server and chain tags.
func (s *Server) ToOutbounds(tag, via string) (profile, transport map[string]any) {
	profile = s.ToOutbound(tag)
	if profile == nil {
		return nil, nil
	}
	dialer := profile
	if s.Type == TypeShadowsocks && s.ShadowTLS != nil {
		transport = map[string]any{
			"type":        "shadowtls",
			"tag":         profile["detour"],
			"version":     3,
			"server":      s.Server,
			"server_port": s.ServerPort,
			"password":    s.ShadowTLS.Password,
			"tls":         map[string]any{"enabled": true, "server_name": s.ShadowTLS.SNI},
		}
		dialer = transport
	}
	if via != "" {
		dialer["detour"] = via
	}
	return profile, transport
}

func (s *Server) vmessOutbound(tag string) map[string]any {
	o := map[string]any{
		"type":        TypeVMess,
		"tag":         tag,
		"server":      s.Server,
		"server_port": s.ServerPort,
		"uuid":        s.UUID,
		"alter_id":    s.AlterID,
		"security":    "auto",
	}
	if tls := s.tlsBlock(); tls != nil {
		o["tls"] = tls
	}
	if t := s.transportBlock(); t != nil {
		o["transport"] = t
	}
	return o
}

// hysteria2Outbound builds a QUIC-based outbound: TLS is mandatory and there
// is no uTLS/REALITY, transport or multiplex.
func (s *Server) hysteria2Outbound(tag string) map[string]any {
	o := map[string]any{
		"type":     TypeHysteria2,
		"tag":      tag,
		"server":   s.Server,
		"password": s.Password,
		"tls":      s.quicTLSBlock(),
	}
	if s.ServerPort > 0 {
		o["server_port"] = s.ServerPort
	}
	if len(s.ServerPorts) > 0 {
		o["server_ports"] = s.ServerPorts
		if s.HopInterval != "" {
			o["hop_interval"] = s.HopInterval
		}
	}
	if s.UpMbps > 0 {
		o["up_mbps"] = s.UpMbps
	}
	if s.DownMbps > 0 {
		o["down_mbps"] = s.DownMbps
	}
	if s.ObfsPassword != "" {
		o["obfs"] = map[string]any{"type": "salamander", "password": s.ObfsPassword}
	}
	return o
}

// tuicOutbound builds a TUIC v5 outbound. Like hysteria2 it is QUIC: TLS is
// mandatory, no uTLS/REALITY, transport or multiplex.
func (s *Server) tuicOutbound(tag string) map[string]any {
	tls := s.quicTLSBlock()
	// sing-box sends no ALPN by default, while TUIC servers almost always
	// require h3 — the QUIC handshake would fail with "no application protocol".
	if len(s.ALPN) == 0 {
		tls["alpn"] = []string{"h3"}
	}
	if s.DisableSNI {
		tls["disable_sni"] = true
	}
	o := map[string]any{
		"type":        TypeTUIC,
		"tag":         tag,
		"server":      s.Server,
		"server_port": s.ServerPort,
		"uuid":        s.UUID,
		"password":    s.Password,
		"tls":         tls,
	}
	if s.CongestionControl != "" {
		o["congestion_control"] = s.CongestionControl
	}
	if s.UDPRelayMode != "" {
		o["udp_relay_mode"] = s.UDPRelayMode
	}
	if s.ZeroRTT {
		o["zero_rtt_handshake"] = true
	}
	return o
}

// anytlsOutbound builds an AnyTLS outbound: TLS is mandatory (uTLS and
// REALITY work), there is no transport, and it pools its own sessions instead
// of multiplex.
func (s *Server) anytlsOutbound(tag string) map[string]any {
	return map[string]any{
		"type":        TypeAnyTLS,
		"tag":         tag,
		"server":      s.Server,
		"server_port": s.ServerPort,
		"password":    s.Password,
		"tls":         s.fullTLSBlock(),
	}
}

// quicTLSBlock is the always-enabled TLS object without uTLS/REALITY, which
// QUIC-based protocols don't support.
func (s *Server) quicTLSBlock() map[string]any {
	tls := map[string]any{"enabled": true}
	if s.SNI != "" {
		tls["server_name"] = s.SNI
	}
	if len(s.ALPN) > 0 {
		tls["alpn"] = s.ALPN
	}
	if s.Insecure {
		tls["insecure"] = true
	}
	return tls
}

// tlsBlock builds the sing-box "tls" object, or nil if TLS is disabled.
func (s *Server) tlsBlock() map[string]any {
	if !s.TLS {
		return nil
	}
	return s.fullTLSBlock()
}

// fullTLSBlock is the enabled TLS object with uTLS/REALITY, regardless of the
// TLS flag — for protocols that mandate TLS (trojan, anytls).
func (s *Server) fullTLSBlock() map[string]any {
	tls := s.quicTLSBlock()
	if s.Fingerprint != "" {
		tls["utls"] = map[string]any{"enabled": true, "fingerprint": s.Fingerprint}
	}
	if s.PublicKey != "" {
		reality := map[string]any{"enabled": true, "public_key": s.PublicKey}
		if s.ShortID != "" {
			reality["short_id"] = s.ShortID
		}
		tls["reality"] = reality
		// REALITY requires a uTLS fingerprint; default to chrome.
		if s.Fingerprint == "" {
			tls["utls"] = map[string]any{"enabled": true, "fingerprint": "chrome"}
		}
	}
	return tls
}

// transportBlock builds the sing-box "transport" object for ws/grpc/http, or
// nil for plain TCP.
func (s *Server) transportBlock() map[string]any {
	switch s.Network {
	case "ws":
		t := map[string]any{"type": "ws"}
		if s.WSPath != "" {
			t["path"] = s.WSPath
		}
		if s.WSHost != "" {
			t["headers"] = map[string]any{"Host": s.WSHost}
		}
		return t
	case "grpc":
		t := map[string]any{"type": "grpc"}
		if s.GRPCService != "" {
			t["service_name"] = s.GRPCService
		}
		return t
	case "http":
		return map[string]any{"type": "http"}
	default:
		return nil
	}
}

func (s *Server) packetEncoding() string {
	// xudp is the common default for VLESS; harmless when unused.
	return "xudp"
}
