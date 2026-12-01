package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/CoOre/keenetic-sing-box-ui/internal/config"
	"github.com/CoOre/keenetic-sing-box-ui/internal/settings"
	"github.com/CoOre/keenetic-sing-box-ui/internal/trace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/idna"
)

type routeIP struct {
	IP      string            `json:"ip"`
	Verdict string            `json:"verdict"`
	Source  string            `json:"verdict_source"`
	Matches []trace.RuleMatch `json:"matches,omitempty"`
}
type routeReport struct {
	Target           string            `json:"target"`
	Mode             string            `json:"mode"`
	TCPOnly          bool              `json:"tcp_only"`
	DNSFailed        bool              `json:"dns_failed"`
	CaptureInstalled *bool             `json:"capture_installed,omitempty"`
	Matches          []trace.RuleMatch `json:"domain_matches,omitempty"`
	IPs              []routeIP         `json:"ips"`
	Confirmed        bool              `json:"all_ips_captured_by_proxy"`
}

func safeMatches(matches []trace.RuleMatch) []trace.RuleMatch {
	for i := range matches {
		matches[i].ListURL = ""
	}
	return matches
}

func hostname(s string) (string, error) {
	invalid := errors.New("укажите одно полное доменное имя")
	s = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	s, err := idna.Lookup.ToASCII(s)
	if err != nil || len(s) > 253 || !strings.Contains(s, ".") {
		return "", invalid
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return "", invalid
	}
	for _, label := range strings.Split(s, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", invalid
		}
		for _, c := range label {
			valid := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-'
			if !valid {
				return "", invalid
			}
		}
	}
	return s, nil
}

func (m *routeMCP) report(ctx context.Context, target string) (routeReport, error) {
	if ip, err := netip.ParseAddr(target); err == nil {
		target = ip.String()
	} else {
		target, err = hostname(target)
		if err != nil {
			return routeReport{}, err
		}
	}
	rep, err := m.traceRoute(ctx, target)
	if err != nil {
		return routeReport{}, errors.New("диагностика недоступна")
	}
	r := routeReport{Target: rep.Target, Mode: rep.Mode, TCPOnly: rep.Mode == "redirect", DNSFailed: rep.ResolveError != "", CaptureInstalled: rep.CaptureInstalled, Matches: safeMatches(rep.DomainMatches), IPs: []routeIP{}}
	r.Confirmed = len(rep.IPs) > 0 && rep.CaptureInstalled != nil && *rep.CaptureInstalled && !r.DNSFailed
	for _, ip := range rep.IPs {
		r.IPs = append(r.IPs, routeIP{ip.IP, ip.Verdict, ip.VerdictSource, safeMatches(ip.Matches)})
		r.Confirmed = r.Confirmed && ip.Verdict == "proxy" && ip.VerdictSource == "live"
	}
	return r, nil
}

// The applied firewall policy has inputs (e.g. exclude CIDRs and policy
// binding) that are absent from sing-box JSON. Remember both after activation.
func activationDigest(b builtConfig) []byte {
	raw, _ := json.Marshal([]any{json.RawMessage(b.body), transparentConfigFromSettings(b.st, b.listCIDRs), b.st.RouteDomains})
	sum := sha256.Sum256(raw)
	return sum[:]
}
func (h *handlers) activationPath() string {
	return filepath.Join(filepath.Dir(h.d.Config.Path), "ksbui-applied.sha256")
}
func (h *handlers) recordActivation(b builtConfig) error {
	return writePrivateFile(h.activationPath(), activationDigest(b))
}

type routePlan struct {
	networks    []networkChange
	domain      string
	fingerprint [32]byte
	expires     time.Time
	warnings    []string
	result      *applyReport
}
type previewReport struct {
	planInfo
	Route     routeReport `json:"route"`
	Message   string      `json:"message"`
	AddDomain string      `json:"add_route_domain,omitempty"`
}

type planInfo struct {
	PlanID            string   `json:"plan_id,omitempty"`
	Restart           bool     `json:"restart_required"`
	AdditionalChanges []string `json:"additional_changes,omitempty"`
	Warnings          []string `json:"warnings,omitempty"`
}
type applyReport struct {
	SettingsSaved   bool         `json:"settings_saved"`
	ConfigSaved     bool         `json:"config_saved"`
	Restarted       bool         `json:"restarted"`
	FirewallApplied bool         `json:"firewall_applied"`
	Message         string       `json:"message"`
	Route           *routeReport `json:"route,omitempty"`
}

type routeCandidate struct {
	previous settings.Settings
	builtConfig
	fingerprint       [32]byte
	additionalChanges []string
}

func (m *routeMCP) candidate(plan *routePlan) (routeCandidate, error) {
	base, _, err := m.buildConfig(nil)
	if err != nil {
		return routeCandidate{}, errors.New("не удалось собрать текущую конфигурацию")
	}
	current, err := m.d.Config.Read()
	marker, merr := os.ReadFile(m.activationPath())
	if err == nil && !bytes.Equal(current, base.body) {
		var running, saved map[string]json.RawMessage
		if json.Unmarshal(current, &running) == nil && json.Unmarshal(base.body, &saved) == nil {
			var fields []string
			for _, key := range []string{"log", "inbounds", "outbounds", "dns", "route", "experimental"} {
				if !bytes.Equal(running[key], saved[key]) {
					fields = append(fields, key)
				}
			}
			if len(fields) > 0 {
				return routeCandidate{}, fmt.Errorf("отложенные изменения в разделах %s. Проверьте и примените их в панели", strings.Join(fields, ", "))
			}
		}
	}
	if err != nil || merr != nil || !bytes.Equal(current, base.body) {
		return routeCandidate{}, errors.New("невозможно подтвердить, что сохранённая конфигурация и правила firewall уже применены. Проверьте настройки в панели и выполните применение с перезапуском")
	}
	var changes []string
	if !bytes.Equal(marker, activationDigest(base)) {
		// This firewall-only toggle has an unambiguous diff. For other
		// changes we cannot reconstruct the old rules from a digest.
		previous := base
		previous.st.UseConntrack = !base.st.UseConntrack
		if !bytes.Equal(marker, activationDigest(previous)) {
			return routeCandidate{}, errors.New("изменились сохранённые правила firewall или активная конфигурация. Проверьте и примените их в панели")
		}
		changes = []string{fmt.Sprintf("Будет также применена сохранённая настройка use_conntrack = %t", base.st.UseConntrack)}
	}
	st := base.st
	if st.InboundMode != "tproxy" && st.InboundMode != "redirect" {
		return routeCandidate{}, errors.New("нужен режим TProxy или REDIRECT")
	}
	if plan.networks != nil {
		st.RouteCIDR = editNetworks(st.RouteCIDR, plan.networks, "route_cidr")
		st.ExcludeCIDR = editNetworks(st.ExcludeCIDR, plan.networks, "exclude_cidr")
	} else {
		st.RouteDomains = append(st.RouteDomains, plan.domain)
	}
	b, _, err := m.buildWithSettings(st, nil)
	if err != nil {
		return routeCandidate{}, errors.New("не удалось собрать предложенную конфигурацию")
	}
	raw, _ := json.Marshal([]any{marker, base.st, b.st, activationDigest(b)})
	return routeCandidate{previous: base.st, builtConfig: b, fingerprint: sha256.Sum256(raw), additionalChanges: changes}, nil
}

func (m *routeMCP) preview(ctx context.Context, _ *mcp.CallToolRequest, in domainInput) (*mcp.CallToolResult, previewReport, error) {
	var out previewReport
	d, err := hostname(in.Domain)
	if err != nil {
		return nil, out, err
	}
	m.d.ConfigMu.Lock()
	defer m.d.ConfigMu.Unlock()
	out.Route, err = m.report(ctx, d)
	if err != nil {
		return nil, out, err
	}
	switch {
	case out.Route.Confirmed:
		out.Message = "Маршрут уже подтверждён"
	case out.Route.Mode != "redirect" && out.Route.Mode != "tproxy":
		out.Message = "Добавление домена доступно в TProxy и REDIRECT"
	default:
		for _, match := range out.Route.Matches {
			if match.Source == "route_domains" && match.Match == "exact" {
				out.Message = "Домен уже сохранён. Проверьте DNS, результат по каждому IP и наличие перехвата."
				return nil, out, nil
			}
		}
		for _, ip := range out.Route.IPs {
			if ip.Verdict == "reject" || ip.Verdict == "bypass" {
				out.Message = "Для адреса действует блокировка или исключение. Добавление домена не изменит приоритет правила."
				return nil, out, nil
			}
		}
		plan := &routePlan{domain: d}
		info, err := m.preparePlan(ctx, plan)
		if err != nil {
			return nil, out, err
		}
		out.planInfo = info
		out.AddDomain = d
		out.Message = "Добавить домен в route_domains и перезапустить sing-box. План действует 5 минут."
	}
	return nil, out, nil
}

// preparePlan validates the whole candidate and publishes one expiring plan.
func (m *routeMCP) preparePlan(ctx context.Context, p *routePlan) (planInfo, error) {
	var info planInfo
	candidate, err := m.candidate(p)
	if err != nil {
		return info, err
	}
	warnings, err := m.checkCandidate(ctx, candidate.builtConfig)
	if err != nil {
		return info, err
	}
	now := time.Now()
	for id, existing := range m.plans {
		if !now.Before(existing.expires) {
			delete(m.plans, id)
		}
	}
	if len(m.plans) >= 64 {
		return info, errors.New("слишком много активных планов")
	}
	p.fingerprint = candidate.fingerprint
	p.expires = now.Add(5 * time.Minute)
	p.warnings = warnings
	info = planInfo{PlanID: randomID(), Restart: true, Warnings: warnings, AdditionalChanges: candidate.additionalChanges}
	m.plans[info.PlanID] = p
	return info, nil
}

func (m *routeMCP) checkCandidate(ctx context.Context, b builtConfig) ([]string, error) {
	if m.d.Checker == nil {
		return nil, errors.New("sing-box check недоступен")
	}
	check, warnings := m.validateConfig(ctx, b.body)
	if !check.OK {
		return nil, errors.New("конфигурация не прошла проверку. Подробности доступны в панели")
	}
	var safe []string
	if len(warnings) > 0 {
		safe = append(safe, "В настройках указан отсутствующий сетевой интерфейс.")
	}
	for _, w := range b.warnings {
		msg := "В конфигурации есть цепочка с недоступным сервером."
		if strings.HasPrefix(w, "custom.json ") {
			msg = "Дополнения custom.json переопределяют часть сгенерированного конфига."
		}
		if !slices.Contains(safe, msg) {
			safe = append(safe, msg)
		}
	}
	return safe, nil
}

func (m *routeMCP) apply(ctx context.Context, _ *mcp.CallToolRequest, in applyInput) (*mcp.CallToolResult, applyReport, error) {
	var out applyReport
	m.d.ConfigMu.Lock()
	defer m.d.ConfigMu.Unlock()
	p := m.plans[in.PlanID]
	if p == nil || !time.Now().Before(p.expires) {
		return nil, out, errors.New("план истёк или неизвестен. Повторите предпросмотр")
	}
	if p.result != nil {
		return nil, *p.result, nil
	}
	candidate, err := m.candidate(p)
	if err != nil || candidate.fingerprint != p.fingerprint {
		return nil, out, errors.New("исходное состояние изменилось. Повторите предпросмотр")
	}
	b := candidate.builtConfig
	warnings, err := m.checkCandidate(ctx, b)
	if err != nil {
		return nil, out, err
	}
	if !slices.Equal(warnings, p.warnings) {
		return nil, out, errors.New("предупреждения изменились. Повторите предпросмотр")
	}
	if err = ctx.Err(); err != nil {
		return nil, out, err
	}
	if _, err = m.d.Settings.Save(b.st); err != nil {
		return nil, out, errors.New("не удалось записать настройки")
	}
	out.SettingsSaved = true
	// Finish activation even if the client disconnects, so retries get the
	// original outcome. Keep the approved build instead of rebuilding it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	res, _, err := m.activateBuilt(ctx, b, true, serversApplyResp{})
	out.ConfigSaved = res.Applied
	if err != nil {
		var committed *config.PostCommitError
		out.ConfigSaved = errors.As(err, &committed)
		if !out.ConfigSaved {
			if _, rollbackErr := m.d.Settings.Save(candidate.previous); rollbackErr == nil {
				out.SettingsSaved = false
			}
		}
	}
	out.Restarted = res.Restart != nil && res.RestartError == ""
	out.FirewallApplied = res.FirewallMode != "" && res.FirewallError == ""
	if p.domain != "" {
		if report, traceErr := m.report(ctx, p.domain); traceErr == nil {
			out.Route = &report
		}
	}
	switch {
	case !out.SettingsSaved:
		out.Message = "Сохранение конфига не удалось. Восстановлены прежние настройки."
	case err != nil || !out.Restarted || !out.FirewallApplied:
		out.Message = "Применение завершилось частично. Проверьте этапы и диагностику в панели."
	case p.networks != nil:
		out.Message = "Пакет изменений применён. Для проверки конкретного IP используйте trace_route."
	case out.Route != nil && out.Route.Confirmed:
		out.Message = "Маршрут подтверждён для всех полученных IP."
	default:
		out.Message = "Правило сохранено, маршрут пока не подтверждён. Повторите trace_route после обновления DNS."
	}
	p.result = &out
	p.expires = time.Now().Add(5 * time.Minute)
	return nil, out, nil
}
