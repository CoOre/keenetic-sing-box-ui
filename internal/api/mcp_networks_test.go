package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/CoOre/keenetic-sing-box-ui/internal/settings"
)

func TestNetworkDiffPreservesExistingEntries(t *testing.T) {
	st := settings.Settings{
		RouteCIDR:   []string{"# operator note", " 8.8.8.8 ", "8.8.8.8/32", "1.1.1.1"},
		ExcludeCIDR: []string{"1.0.0.1"},
	}
	out, err := networkDiff(st, []networkChange{
		{"route_cidr", "remove", "8.8.8.8/32"},
		{"route_cidr", "add", "9.9.9.7/24"},
		{"route_cidr", "add", "9.9.9.0/24"},
		{"route_cidr", "add", "1.1.1.1/32"},
		{"exclude_cidr", "remove", "1.0.0.0/24"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []networkChange{{"route_cidr", "remove", "8.8.8.8/32"}, {"route_cidr", "add", "9.9.9.0/24"}}
	if !slices.Equal(out.Changes, want) || len(out.Notes) != 5 {
		t.Fatal(out)
	}
	edited := editNetworks(st.RouteCIDR, out.Changes, "route_cidr")
	if !slices.Equal(edited, []string{"# operator note", "1.1.1.1", "9.9.9.0/24"}) || len(st.RouteCIDR) != 4 {
		t.Fatal(edited, st)
	}
	if got := editNetworks(st.ExcludeCIDR, out.Changes, "exclude_cidr"); !slices.Equal(got, st.ExcludeCIDR) {
		t.Fatal(got)
	}
}

func TestNetworkPlanValidationAndStaleness(t *testing.T) {
	e, f := routeFixture(t)
	m := &routeMCP{handlers: &handlers{d: e.deps}, plans: map[string]*routePlan{}}
	ctx := context.Background()
	valid := networkChange{"route_cidr", "add", "9.9.9.0/24"}
	for _, bad := range []networkChange{
		{"reject_cidr", "add", "9.9.9.9"},
		{"route_cidr", "replace", "9.9.9.9"},
		{"route_cidr", "add", "2001:db8::/32"},
		{"route_cidr", "add", "1.0.0.0/33"},
		{"route_cidr", "add", "0.0.0.0/0"},
		{"route_cidr", "remove", "9.9.9.7/24"},
	} {
		_, _, err := m.previewNetworks(ctx, nil, networkInput{[]networkChange{valid, bad}})
		if err == nil || len(m.plans) != 0 {
			t.Fatal("expected entire batch to be rejected", bad)
		}
	}
	_, plan, err := m.previewNetworks(ctx, nil, networkInput{[]networkChange{valid, {"route_cidr", "add", "203.0.113.1"}}})
	if err != nil || !strings.Contains(strings.Join(plan.Notes, " "), "203.0.113.0/24") {
		t.Fatal(plan, err)
	}
	st, _ := e.deps.Settings.Get()
	st.ExcludeCIDR = []string{"1.1.1.1/32"}
	if _, err = e.deps.Settings.Save(st); err != nil {
		t.Fatal(err)
	}
	if _, _, err = m.apply(ctx, nil, applyInput{plan.PlanID}); err == nil {
		t.Fatal("stale network plan accepted")
	}
	latest, _ := e.deps.Settings.Get()
	if len(latest.RouteCIDR) != 0 || !slices.Equal(latest.ExcludeCIDR, st.ExcludeCIDR) || f.count != 1 {
		t.Fatal("plan overwrote concurrent change")
	}
}
