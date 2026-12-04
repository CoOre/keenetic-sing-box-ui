package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CoOre/keenetic-sing-box-ui/internal/cmdrun"
	"github.com/CoOre/keenetic-sing-box-ui/internal/transparent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/dns/dnsmessage"
)

type testFirewall struct {
	*transparent.Engine
	route  bool
	mixed  bool
	reject bool
	bypass bool
	fail   bool
	count  int
}

func (f *testFirewall) CaptureInstalled(context.Context, transparent.Config) bool { return true }
func (f *testFirewall) TestSetMembership(_ context.Context, ip string) transparent.SetMembership {
	return transparent.SetMembership{Route: f.route || (f.mixed && ip == "192.0.2.1"), Reject: f.reject, Exclude: f.bypass}
}
func (f *testFirewall) Up(context.Context, transparent.Config) error {
	f.count++
	if f.fail {
		return errors.New("firewall failed")
	}
	return nil
}

func routeFixture(t *testing.T) (*testEnv, *testFirewall) {
	t.Helper()
	e := newEnv(t)
	f := &testFirewall{}
	e.deps.Firewall = f
	dns, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dns.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := dns.ReadFrom(buf)
			if err != nil {
				return
			}
			var msg dnsmessage.Message
			if msg.Unpack(buf[:n]) != nil || len(msg.Questions) != 1 {
				continue
			}
			msg.Response = true
			msg.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: msg.Questions[0].Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 10}, Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 1}}}}
			second := msg.Answers[0]
			second.Body = &dnsmessage.AResource{A: [4]byte{192, 0, 2, 2}}
			msg.Answers = append(msg.Answers, second)
			wire, _ := msg.Pack()
			dns.WriteTo(wire, addr)
		}
	}()
	st, _ := e.deps.Settings.Get()
	st.InboundMode = "redirect"
	st.DNS.InterceptClients = true
	st.DNS.Port = dns.LocalAddr().(*net.UDPAddr).Port
	if _, err = e.deps.Settings.Save(st); err != nil {
		t.Fatal(err)
	}
	name := e.deps.Service.InitPath
	os.MkdirAll(filepath.Dir(name), 0755)
	os.WriteFile(name, []byte("# fixture"), 0700)
	for _, op := range []struct{ path, body string }{{"/api/servers", `{"type":"vless","server":"h","server_port":1,"uuid":"u"}`}, {"/api/servers/apply", `{"restart":true}`}} {
		r := e.bearer("POST", op.path, []byte(op.body))
		b := readAll(t, r)
		if r.StatusCode != 200 {
			t.Fatalf("%s: %s", op.path, b)
		}
	}
	return e, f
}

type withBearer struct {
	token     string
	transport http.RoundTripper
}

func (a withBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	req.Header.Set("Authorization", "Bearer "+a.token)
	return a.transport.RoundTrip(req)
}

func TestMCPOverHTTPS(t *testing.T) {
	e, f := routeFixture(t)
	srv := httptest.NewTLSServer(e.srv.Config.Handler)
	defer srv.Close()
	request := func(method, path, token, origin string) (int, []byte) {
		req, _ := http.NewRequest(method, srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}
	if status, _ := request("GET", "/mcp", "", ""); status != 404 {
		t.Fatal(status)
	}
	status, b := request("POST", "/api/mcp/access", tokenForTest, "")
	var cred struct{ Token string }
	if status != 200 || json.Unmarshal(b, &cred) != nil || cred.Token == "" {
		t.Fatal(status)
	}
	if status, _ = request("GET", "/api/settings", cred.Token, ""); status != 401 {
		t.Fatal(status)
	}
	if status, _ = request("GET", "/mcp", tokenForTest, ""); status != 401 {
		t.Fatal(status)
	}
	if status, _ = request("GET", "/mcp", cred.Token, "https://outside.invalid"); status != 403 {
		t.Fatal(status)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: withBearer{cred.Token, srv.Client().Transport}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil || len(listed.Tools) != 4 {
		t.Fatalf("tools %v, %v", listed, err)
	}
	call := func(name, key string, value any, out any) {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{key: value}})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			t.Fatalf("%s: %v", name, res.Content[0])
		}
		data, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatal(err)
		}
	}
	var trace routeReport
	call("trace_route", "target", "route.example", &trace)
	if trace.Mode != "redirect" || !trace.TCPOnly || len(trace.IPs) != 2 || trace.Confirmed {
		t.Fatalf("%+v", trace)
	}
	var preview previewReport
	call("plan_domain_route", "domain", "Route.Example.", &preview)
	if preview.PlanID == "" || preview.AddDomain != "route.example" || !preview.Restart || f.count != 1 {
		t.Fatalf("%+v", preview)
	}
	st, _ := e.deps.Settings.Get()
	if len(st.RouteDomains) != 0 {
		t.Fatal("preview persisted settings")
	}
	f.route = true
	for range 2 {
		var applied applyReport
		call("apply_domain_route", "plan_id", preview.PlanID, &applied)
		if !applied.Restarted || !applied.ConfigSaved || !applied.FirewallApplied || applied.Route == nil || !applied.Route.Confirmed || f.count != 2 {
			t.Fatalf("%+v count %d", applied, f.count)
		}
	}
	batch := networkInput{Changes: []networkChange{{"route_cidr", "add", "9.9.9.0/24"}, {"exclude_cidr", "add", "9.9.9.9"}}}
	var netPlan networkPreview
	call("plan_network_routes", "changes", batch.Changes, &netPlan)
	if netPlan.PlanID == "" || len(netPlan.Changes) != 2 || len(netPlan.Notes) == 0 || !netPlan.Restart {
		t.Fatalf("network plan: %+v", netPlan)
	}
	st, _ = e.deps.Settings.Get()
	if len(st.RouteCIDR)+len(st.ExcludeCIDR) != 0 || f.count != 2 {
		t.Fatal("preview mutated routes")
	}
	for range 2 {
		var applied applyReport
		call("apply_domain_route", "plan_id", netPlan.PlanID, &applied)
		if !applied.FirewallApplied || !applied.Restarted || f.count != 3 || applied.Route != nil {
			t.Fatalf("network apply: %+v", applied)
		}
	}
	st, _ = e.deps.Settings.Get()
	if !slices.Equal(st.RouteCIDR, []string{"9.9.9.0/24"}) || !slices.Equal(st.ExcludeCIDR, []string{"9.9.9.9/32"}) || !slices.Contains(st.RouteDomains, "route.example") {
		t.Fatalf("unexpected persisted lists: %+v", st)
	}
	var unchanged networkPreview
	call("plan_network_routes", "changes", batch.Changes, &unchanged)
	if unchanged.Restart || unchanged.PlanID != "" || len(unchanged.Changes) != 0 {
		t.Fatal(unchanged)
	}
	remove := []networkChange{{"route_cidr", "remove", "9.9.9.0/24"}, {"exclude_cidr", "remove", "9.9.9.9/32"}}
	var removal networkPreview
	call("plan_network_routes", "changes", remove, &removal)
	var removed applyReport
	call("apply_domain_route", "plan_id", removal.PlanID, &removed)
	st, _ = e.deps.Settings.Get()
	if len(st.RouteCIDR)+len(st.ExcludeCIDR) != 0 || !removed.Restarted || f.count != 4 {
		t.Fatal("removal failed", removed)
	}
	status, newBody := request("POST", "/api/mcp/access", tokenForTest, "")
	var rotated struct{ Token string }
	if status != 200 || json.Unmarshal(newBody, &rotated) != nil || rotated.Token == cred.Token {
		t.Fatal("rotation failed")
	}
	if status, _ = request("GET", "/mcp", cred.Token, ""); status != 401 {
		t.Fatal("old token accepted", status)
	}
	status, _ = request("DELETE", "/api/mcp/access", tokenForTest, "")
	if status != 204 {
		t.Fatal(status)
	}
	if status, _ = request("GET", "/mcp", rotated.Token, ""); status != 404 {
		t.Fatal(status)
	}
}

func TestRoutePlanFailure(t *testing.T) {
	for _, reason := range []string{"expired", "settings changed", "check failed", "firewall failed", "restart failed", "config write failed"} {
		t.Run(reason, func(t *testing.T) {
			e, f := routeFixture(t)
			m := &routeMCP{handlers: &handlers{d: e.deps}, plans: map[string]*routePlan{}}
			ctx := context.Background()
			_, p, err := m.preview(ctx, nil, domainInput{"route.example"})
			if err != nil || p.PlanID == "" {
				t.Fatalf("%+v %v", p, err)
			}
			before, _ := e.deps.Config.Read()
			st, _ := e.deps.Settings.Get()
			switch reason {
			case "expired":
				m.plans[p.PlanID].expires = time.Now()
			case "settings changed":
				st.PolicyName = "different"
				e.deps.Settings.Save(st)
			case "check failed":
				e.runner.Responses[e.deps.Checker.SingBoxBin] = cmdrun.FakeResponse{Err: errIntentional}
			case "firewall failed":
				f.fail = true
			case "restart failed":
				e.runner.Responses["sh"] = cmdrun.FakeResponse{Err: errIntentional}
			case "config write failed":
				os.Mkdir(e.deps.Config.Path+".new", 0700)
			}
			_, r, err := m.apply(ctx, nil, applyInput{p.PlanID})
			switch reason {
			case "firewall failed", "restart failed", "config write failed":
				if err != nil || (reason != "config write failed" && !strings.Contains(r.Message, "частично")) {
					t.Fatalf("%+v %v", r, err)
				}
				if reason == "firewall failed" && (r.FirewallApplied || !r.Restarted) {
					t.Fatal(r)
				}
				if reason == "restart failed" && (r.Restarted || !r.ConfigSaved) {
					t.Fatal(r)
				}
				if reason == "config write failed" && (r.SettingsSaved || r.ConfigSaved || r.Restarted) {
					t.Fatal(r)
				}
			default:
				after, _ := e.deps.Config.Read()
				s, _ := e.deps.Settings.Get()
				if err == nil || !bytes.Equal(before, after) || len(s.RouteDomains) != 0 || f.count != 1 {
					t.Fatal("precondition failed after mutation", r, err)
				}
			}
		})
	}
}

func TestRoutePreviewDecisions(t *testing.T) {
	for _, scenario := range []string{"mixed IPs", "already routed", "existing rule", "reject", "exclude", "tun", "socks", "known pending change", "unreviewed firewall change", "legacy baseline"} {
		t.Run(scenario, func(t *testing.T) {
			e, f := routeFixture(t)
			m := &routeMCP{handlers: &handlers{d: e.deps}, plans: map[string]*routePlan{}}
			st, _ := e.deps.Settings.Get()
			switch scenario {
			case "mixed IPs":
				f.mixed = true
			case "already routed":
				f.route = true
			case "existing rule":
				st.RouteDomains = []string{"route.example"}
			case "reject":
				f.reject = true
			case "exclude":
				f.bypass = true
			case "tun", "socks":
				st.InboundMode = scenario
			case "known pending change":
				st.UseConntrack = !st.UseConntrack
			case "unreviewed firewall change":
				st.PolicyName = "other"
			case "legacy baseline":
				os.Remove(m.activationPath())
			}
			e.deps.Settings.Save(st)
			_, p, err := m.preview(context.Background(), nil, domainInput{"route.example"})
			switch scenario {
			case "mixed IPs":
				if err != nil || p.PlanID == "" || p.Route.Confirmed || len(p.Route.IPs) != 2 || p.Route.IPs[0].Verdict == p.Route.IPs[1].Verdict {
					t.Fatalf("%+v %v", p, err)
				}
			case "known pending change":
				if err != nil || len(p.AdditionalChanges) != 1 || p.PlanID == "" {
					t.Fatalf("%+v %v", p, err)
				}
			case "legacy baseline", "unreviewed firewall change":
				if err == nil || p.PlanID != "" {
					t.Fatalf("%+v %v", p, err)
				}
			default:
				if err != nil || p.PlanID != "" || p.Restart || p.Message == "" {
					t.Fatalf("%+v %v", p, err)
				}
			}
		})
	}
}

func TestRoutePreviewWithLegacyAutoGroup(t *testing.T) {
	e, _ := routeFixture(t)
	second := e.bearer("POST", "/api/servers", []byte(`{"type":"trojan","server":"two.example","server_port":443,"password":"pw"}`))
	if body := readAll(t, second); second.StatusCode != 200 {
		t.Fatalf("add server: %s", body)
	}
	m := &routeMCP{handlers: &handlers{e.deps}, plans: map[string]*routePlan{}}
	b, _, err := m.buildConfig(nil)
	if err != nil {
		t.Fatal(err)
	}

	// Reproduce the old generator's encoding, including its activation digest.
	var legacy map[string]any
	mustJSON(t, b.body, &legacy)
	groupFound := false
	for _, v := range legacy["outbounds"].([]any) {
		out := v.(map[string]any)
		if out["tag"] == "auto" && out["type"] == "urltest" {
			delete(out, "tolerance")
			groupFound = true
		}
	}
	if !groupFound {
		t.Fatal("missing legacy auto group")
	}
	b.body, err = json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.deps.Config.Write(b.body); err != nil {
		t.Fatal(err)
	}
	if err := m.recordActivation(b); err != nil {
		t.Fatal(err)
	}
	_, plan, err := m.preview(context.Background(), nil, domainInput{"route.example"})
	if err != nil || plan.PlanID == "" {
		t.Fatalf("legacy auto blocked preview: %+v %v", plan, err)
	}
}
