package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CoOre/keenetic-sing-box-ui/internal/cmdrun"
	"github.com/CoOre/keenetic-sing-box-ui/internal/subs"
)

func TestConfigReportFailedLaunch(t *testing.T) {
	e := newEnv(t)
	const secret = "private-subscription-token"
	const live = `{"password":"private-subscription-token"}`
	if _, err := e.deps.Config.Write([]byte(live)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(e.paths.SingBoxBin), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.paths.SingBoxBin, nil, 0755); err != nil {
		t.Fatal(err)
	}
	_, err := e.deps.Subs.Add(subs.Subscription{URL: "https://provider.example/" + secret, HWID: "broken." + secret, LastError: secret})
	if err != nil {
		t.Fatal(err)
	}
	e.runner.Responses[e.paths.SingBoxBin] = cmdrun.FakeResponse{Err: os.ErrNotExist, Stderr: secret}
	e.bearer("POST", "/api/servers", []byte(`{"type":"trojan","server":"one.example","server_port":443,"password":"private-subscription-token"}`)).Body.Close()
	resp := e.bearer("POST", "/api/diag/config-report", nil)
	body := string(readAll(t, resp))
	if resp.StatusCode != http.StatusOK || strings.Contains(body, secret) || strings.Contains(body, "one.example") {
		t.Fatal("unexpected report status or exposure of private fields")
	}
	for _, want := range []string{"не нашла загрузчик", "не удалось запустить sing-box check", "Серверов в настройках — 1", "с ошибкой последнего обновления — 1", "с некорректным ручным HWID — 1"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	after, err := e.deps.Config.Read()
	if err != nil || string(after) != live {
		t.Fatal("report changed live config")
	}
}
