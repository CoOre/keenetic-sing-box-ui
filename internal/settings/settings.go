// Package settings persists UI-level sing-box generation settings that aren't
// per-server: the inbound mode (tun/socks/tproxy), its port, and tun tuning.
package settings

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/CoOre/keenetic-sing-box-ui/internal/config"
)

type Settings struct {
	URLTest     config.URLTestOptions `json:"urltest"`
	InboundMode string                `json:"inbound_mode"` // "tun" | "socks" | "tproxy" | "redirect"
	InboundPort int                   `json:"inbound_port"`
	TunStack    string                `json:"tun_stack"`
	TunMTU      int                   `json:"tun_mtu"`

	// Transparent-routing settings (used by tproxy/redirect modes). In these
	// modes the firewall transparently captures LAN traffic and sing-box's own
	// route rules decide what is proxied: only RouteDomains/RouteCIDR go through
	// the proxy, everything else egresses directly.
	PolicyName   string   `json:"policy_name"`   // bind to a Keenetic policy's fwmark; "" = whole device
	ExcludeCIDR  []string `json:"exclude_cidr"`  // extra destinations to always bypass
	RouteDomains []string `json:"route_domains"` // domains to send through the proxy (via FakeIP)
	RouteCIDR    []string `json:"route_cidr"`    // destination CIDRs to send through the proxy
	UseConntrack bool     `json:"use_conntrack"` // connmark optimization (skip established conns)

	// RejectCIDR holds destination CIDRs to REJECT outright on FORWARD (TCP gets
	// a reset, UDP an ICMP unreachable), for both transparent modes. Its purpose
	// is throttled/blackholed CDN endpoints — typically an ISP-embedded Google
	// Global Cache that returns SYN-ACK but then stalls: rejecting them makes the
	// client (e.g. a browser opening parallel googlevideo connections) instantly
	// give up on the dead node and use a healthy one we route through the proxy,
	// killing the multi-second stall. These are operator-specific, so they're a
	// user-curated list, not a built-in constant.
	RejectCIDR []string `json:"reject_cidr"`

	// Auto-update: the background checker always polls GitHub for new
	// sing-box/UI releases (badge in the UI); these toggles additionally let it
	// install them unattended. UpdateCheckHours is the polling interval.
	AutoUpdateSingBox bool `json:"auto_update_singbox"`
	AutoUpdateUI      bool `json:"auto_update_ui"`
	UpdateCheckHours  int  `json:"update_check_hours"`

	// Multiplex enables sing-box stream multiplexing (h2mux) on the proxy
	// outbounds. Chatty apps (Telegram opens dozens of short-lived TCP
	// connections to its DCs) otherwise pay a full TLS handshake per connection
	// through the proxy chain; muxing collapses them onto a few persistent
	// tunnels. Requires the proxy SERVER to be sing-box (or otherwise accept
	// sing-box multiplex) — incompatible with xray mux.cool.
	Multiplex bool `json:"multiplex"`

	// DNS is the sing-box resolver setup (servers, rules, client intercept).
	// Missing in older settings.json → DefaultDNS (the historical hardcoded
	// block), so no migration is needed.
	DNS config.DNSOptions `json:"dns"`
}

// DNSRedirectPort is the firewall's DNS intercept target: dns-in's port when
// client interception is on in a transparent mode, else 0 (off).
func (s Settings) DNSRedirectPort() int {
	if !s.DNS.InterceptClients || (s.InboundMode != "tproxy" && s.InboundMode != "redirect") {
		return 0
	}
	d := s.DNS
	d.Normalize()
	return d.Port
}

// Defaults: socks/mixed on :2080 — the mode proven to coexist with a router's
// own VPN routing. tun tuning is kept for when tun mode is selected.
func Defaults() Settings {
	return Settings{URLTest: config.DefaultURLTest(), InboundMode: "socks", InboundPort: 2080, TunStack: "gvisor", TunMTU: 1380, UpdateCheckHours: 6, DNS: config.DefaultDNS()}
}

type Store struct {
	Path string
	mu   sync.Mutex
}

func NewStore(path string) *Store { return &Store{Path: path} }

func (s *Store) Get() (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, err := os.ReadFile(s.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Defaults(), nil
		}
		return Settings{}, err
	}
	out := Defaults()
	if err := json.Unmarshal(body, &out); err != nil {
		return Settings{}, err
	}
	out.normalize()
	return out, nil
}

func (s *Store) Save(in Settings) (Settings, error) {
	in.normalize()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil {
		return Settings{}, err
	}
	body, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return Settings{}, err
	}
	tmp := s.Path + ".new"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return Settings{}, err
	}
	if err := os.Rename(tmp, s.Path); err != nil {
		return Settings{}, err
	}
	return in, nil
}

func (s *Settings) normalize() {
	s.URLTest.Normalize()
	switch s.InboundMode {
	case "tun", "socks", "tproxy", "redirect":
	default:
		s.InboundMode = "socks"
	}
	if s.InboundPort <= 0 || s.InboundPort > 65535 {
		s.InboundPort = 2080
	}
	if s.TunStack == "" {
		s.TunStack = "gvisor"
	}
	if s.TunMTU <= 0 {
		s.TunMTU = 1380
	}
	if s.UpdateCheckHours <= 0 {
		s.UpdateCheckHours = 6
	}
	if s.UpdateCheckHours > 168 {
		s.UpdateCheckHours = 168
	}
	s.DNS.Normalize()
}
