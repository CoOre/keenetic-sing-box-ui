package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/CoOre/keenetic-sing-box-ui/internal/cmdrun"
	"github.com/CoOre/keenetic-sing-box-ui/internal/config"
)

func TestURLTestApplyAndSubscriptionRefresh(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(e.deps.Settings.Path, []byte(`{"inbound_mode":"socks"}`), 0600); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string, status int) []byte {
		t.Helper()
		resp := e.bearer(method, path, []byte(body))
		data := readAll(t, resp)
		if resp.StatusCode != status {
			t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, data)
		}
		return data
	}

	var opts config.URLTestOptions
	mustJSON(t, request("GET", "/api/urltest", "", 200), &opts)
	if opts != config.DefaultURLTest() {
		t.Fatalf("legacy settings: %+v", opts)
	}
	if err := os.WriteFile(e.deps.Settings.Path, []byte(`{"urltest":{"interval":"1ms"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	mustJSON(t, request("GET", "/api/urltest", "", 200), &opts)
	if opts.Interval != "30s" {
		t.Fatalf("legacy interval: %q", opts.Interval)
	}
	const custom = `{"url":"https://www.youtube.com/","interval":"1m","tolerance":100}`
	for _, interval := range []string{"30s", "30m"} {
		request("PUT", "/api/urltest", `{"url":"https://x.com","interval":"`+interval+`","tolerance":1}`, 200)
	}
	request("PUT", "/api/urltest", custom, 200)
	for _, bad := range []string{
		`{"url":"http://x.com","interval":"1m","tolerance":1}`,
		`{"url":"https:///path","interval":"1m","tolerance":1}`,
		`{"url":"https://x.com","interval":"0s","tolerance":1}`,
		`{"url":"https://x.com","interval":"1ns","tolerance":1}`,
		`{"url":"https://x.com","interval":"1ms","tolerance":1}`,
		`{"url":"https://x.com","interval":"29.999s","tolerance":1}`,
		`{"url":"https://x.com","interval":"31m","tolerance":1}`,
		`{"url":"https://x.com","interval":"3m","tolerance":0}`,
		`{"url":"https://x.com","interval":"3m","tolerance":65536}`,
	} {
		request("PUT", "/api/urltest", bad, 400)
	}
	request("PUT", "/api/settings", `{"urltest":{"interval":"5m"}}`, 200)

	request("POST", "/api/servers", `{"type":"trojan","server":"one.example","server_port":443,"password":"pw"}`, 200)
	request("POST", "/api/servers/apply", "{}", 200)
	request("POST", "/api/servers", `{"type":"trojan","server":"two.example","server_port":443,"password":"pw"}`, 200)
	request("POST", "/api/servers/apply", "{}", 200)
	checkGroup := func(wantServers int) {
		t.Helper()
		b, err := e.deps.Config.Read()
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Outbounds []struct {
				config.URLTestOptions
				Type, Tag string
				Outbounds []string
			}
		}
		mustJSON(t, b, &cfg)
		for _, o := range cfg.Outbounds {
			if o.Tag == "auto" && o.Type == "urltest" {
				if o.URL != "https://www.youtube.com/" || o.Interval != "1m" || o.Tolerance != 100 || len(o.Outbounds) != wantServers {
					t.Fatalf("auto after apply: %+v", o)
				}
				return
			}
		}
		t.Fatal("missing auto group")
	}
	checkGroup(2)

	if err := os.MkdirAll(filepath.Dir(e.paths.SingBoxInit), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.paths.SingBoxInit, nil, 0755); err != nil {
		t.Fatal(err)
	}
	e.runner.Default = cmdrun.FakeResponse{Stdout: "sing-box is alive"}
	var expanded atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		links := "trojan://pw@three.example:443#three"
		if expanded.Load() {
			links += "\ntrojan://pw@four.example:443#four"
		}
		w.Write([]byte(links))
	}))
	defer provider.Close()
	var refresh subsRefreshResp
	mustJSON(t, request("POST", "/api/subs", `{"url":"`+provider.URL+`","auto_apply":true}`, 200), &refresh)
	if refresh.Apply == nil || !refresh.Apply.Applied || refresh.ApplyError != "" {
		t.Fatalf("auto apply: %+v", refresh)
	}
	checkGroup(3)
	expanded.Store(true)
	path := "/api/subs/" + refresh.Sub.ID + "/refresh"
	var updated subsRefreshResp
	mustJSON(t, request("POST", path, "", 200), &updated)
	if !updated.Changed || updated.Apply == nil || !updated.Apply.Applied || updated.ApplyError != "" {
		t.Fatalf("refresh auto apply: %+v", updated)
	}
	checkGroup(4)
}

// An editor save changes the candidate on disk. Only a successful managed
// start publishes the active snapshot, which also survives UI restarts.
func TestDelayAfterRawConfigSave(t *testing.T) {
	e := newEnv(t)
	body := func(url string) []byte {
		return []byte(`{"outbounds":[{"type":"urltest","tag":"auto","url":"` + url + `"}]}`)
	}
	save := func(url string) {
		t.Helper()
		resp := e.bearer("PUT", "/api/config", body(url))
		if b := readAll(t, resp); resp.StatusCode != 200 {
			t.Fatalf("save: %s", b)
		}
	}
	probe := func(want string, status int) {
		t.Helper()
		h := handlers{e.deps}
		rec := httptest.NewRecorder()
		called := false
		h.delayWithAppliedURL(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
			if got := r.URL.Query().Get("url"); got != want {
				t.Errorf("delay URL = %q, want %q", got, want)
			}
		}))(rec, httptest.NewRequest("GET", "/api/clash/proxies/auto/delay?timeout=5000", nil))
		if rec.Code != status || called != (status == 200) {
			t.Fatalf("delay: %d %s", rec.Code, rec.Body)
		}
	}
	const oldURL = "https://old.example/"
	const newURL = "https://new.example/"
	save(oldURL)
	probe("", http.StatusConflict)
	active := filepath.Join(e.paths.Opt, "var/run/sing-box-active.json")
	if err := os.MkdirAll(filepath.Dir(active), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(active, body(oldURL), 0600); err != nil {
		t.Fatal(err)
	}
	save(newURL)
	probe(oldURL, 200)
	if err := os.WriteFile(active, body(newURL), 0600); err != nil {
		t.Fatal(err)
	}
	probe(newURL, 200)
}
