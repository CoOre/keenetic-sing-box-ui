package api

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/CoOre/keenetic-sing-box-ui/internal/settings"
	"github.com/CoOre/keenetic-sing-box-ui/internal/transparent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type networkChange struct {
	List   string `json:"list" jsonschema:"Managed settings list: route_cidr for proxy or exclude_cidr for direct"`
	Action string `json:"action" jsonschema:"add or remove an exact prefix in this list"`
	CIDR   string `json:"cidr" jsonschema:"IPv4 prefix or a single IPv4 address (treated as /32)"`
}
type networkInput struct {
	Changes []networkChange `json:"changes"`
}
type networkPreview struct {
	planInfo
	requested []networkChange // canonical, unique targets, including no-op requests
	Changes   []networkChange `json:"changes"`
	Notes     []string        `json:"notes,omitempty"`
	Message   string          `json:"message"`
}

// Only touched prefixes are canonicalized. Keep unrelated entries, including
// comments and older representations, in the same order as in the panel.
func editNetworks(entries []string, changes []networkChange, list string) []string {
	remove := map[string]bool{}
	var add []string
	for _, c := range changes {
		if c.List != list {
			continue
		}
		if c.Action == "remove" {
			remove[c.CIDR] = true
		} else {
			add = append(add, c.CIDR)
		}
	}
	if len(remove)+len(add) == 0 {
		return entries
	}
	edited := make([]string, 0, len(entries)+len(add))
	for _, entry := range entries {
		if p, ok := transparent.ParseIPv4Prefix(entry); ok && remove[p.Masked().String()] {
			continue
		}
		edited = append(edited, entry)
	}
	return append(edited, add...)
}

type listPrefix struct {
	list   string
	prefix netip.Prefix
}

func networkDiff(st settings.Settings, requested []networkChange) (networkPreview, error) {
	out := networkPreview{Changes: []networkChange{}}
	if len(requested) == 0 {
		return out, errors.New("укажите хотя бы одну сеть")
	}
	counts := map[listPrefix]int{}
	for list, entries := range map[string][]string{"route_cidr": st.RouteCIDR, "exclude_cidr": st.ExcludeCIDR} {
		for _, raw := range entries {
			if p, ok := transparent.ParseIPv4Prefix(raw); ok {
				counts[listPrefix{list, p.Masked()}]++
			}
		}
	}
	seen := map[listPrefix]string{}
	for i, c := range requested {
		if c.List != "route_cidr" && c.List != "exclude_cidr" {
			return out, fmt.Errorf("изменение %d: list должен быть route_cidr или exclude_cidr", i+1)
		}
		if c.Action != "add" && c.Action != "remove" {
			return out, fmt.Errorf("изменение %d: action должен быть add или remove", i+1)
		}
		p, ok := transparent.ParseIPv4Prefix(c.CIDR)
		if !ok {
			return out, fmt.Errorf("изменение %d: требуется IPv4-адрес или сеть IPv4 в формате CIDR", i+1)
		}
		if p.Bits() == 0 && c.Action == "add" {
			return out, fmt.Errorf("изменение %d: ipset hash:net не поддерживает префикс /0", i+1)
		}
		key := listPrefix{c.List, p.Masked()}
		if p != key.prefix {
			out.Notes = append(out.Notes, fmt.Sprintf("%s приведён к адресу сети %s", p, key.prefix))
		}
		c.CIDR = key.prefix.String()
		if previous, exists := seen[key]; exists {
			if previous != c.Action {
				return out, fmt.Errorf("%s: запрошены и добавление, и удаление %s", c.List, c.CIDR)
			}
			out.Notes = append(out.Notes, fmt.Sprintf("%s: повтор запроса %s %s", c.List, c.Action, c.CIDR))
			continue
		}
		seen[key] = c.Action
		out.requested = append(out.requested, c)
		n := counts[key]
		switch {
		case c.Action == "add" && n > 0:
			out.Notes = append(out.Notes, fmt.Sprintf("%s: %s уже в списке", c.List, c.CIDR))
		case c.Action == "remove" && n == 0:
			out.Notes = append(out.Notes, fmt.Sprintf("%s: точной записи %s нет", c.List, c.CIDR))
		default:
			out.Changes = append(out.Changes, c)
			if n > 1 {
				out.Notes = append(out.Notes, fmt.Sprintf("%s: будут удалены все %d записи %s", c.List, n, c.CIDR))
			}
		}
	}
	return out, nil
}

// Show overlaps against the resulting lists, including rules that will still
// match an address after a removal. Bound output for subscription-sized lists.
func (out *networkPreview) overlaps(list string, entries []string) {
	var prefixes []netip.Prefix
	for _, raw := range entries {
		if p, ok := transparent.ParseIPv4Prefix(raw); ok {
			prefixes = append(prefixes, p.Masked())
		}
	}
	for _, c := range out.requested {
		target := netip.MustParsePrefix(c.CIDR)
		count := 0
		var first netip.Prefix
		for _, p := range prefixes {
			if p == target && list == c.List {
				continue
			}
			if p.Overlaps(target) {
				if count == 0 {
					first = p
				}
				count++
			}
		}
		if count > 0 {
			out.Notes = append(out.Notes, fmt.Sprintf("%s: пересечений в %s после применения: %d (включая %s)", target, list, count, first))
		}
	}
}

func (m *routeMCP) previewNetworks(ctx context.Context, _ *mcp.CallToolRequest, in networkInput) (*mcp.CallToolResult, networkPreview, error) {
	m.d.ConfigMu.Lock()
	defer m.d.ConfigMu.Unlock()
	st, err := m.d.Settings.Get()
	if err != nil {
		return nil, networkPreview{}, err
	}
	if st.InboundMode != "tproxy" && st.InboundMode != "redirect" {
		return nil, networkPreview{}, errors.New("нужен режим TProxy или REDIRECT")
	}
	out, err := networkDiff(st, in.Changes)
	if err != nil {
		return nil, networkPreview{}, err
	}
	out.overlaps("route_cidr", editNetworks(st.RouteCIDR, out.Changes, "route_cidr"))
	out.overlaps("exclude_cidr", editNetworks(st.ExcludeCIDR, out.Changes, "exclude_cidr"))
	out.overlaps("reject_cidr", st.RejectCIDR)
	out.overlaps("встроенных исключениях", transparent.ReservedIPv4())
	if m.d.Lists != nil {
		_, cidrs, err := m.d.Lists.MergedEntries()
		if err != nil {
			return nil, networkPreview{}, errors.New("не удалось прочитать подключённые списки сетей")
		}
		out.overlaps("подключённых списках маршрутизации", cidrs)
	}
	if len(out.Changes) == 0 {
		out.Message = "Списки уже соответствуют запросу."
		return nil, out, nil
	}
	out.planInfo, err = m.preparePlan(ctx, &routePlan{networks: out.Changes})
	if err != nil {
		return nil, out, err
	}
	out.Message = "Проверьте изменения обоих списков. Исключения имеют приоритет над проксированием. Подтверждение пакета перезапустит sing-box один раз."
	return nil, out, nil
}
