package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CoOre/keenetic-sing-box-ui/internal/auth"
	"github.com/CoOre/keenetic-sing-box-ui/internal/backup"
	"github.com/CoOre/keenetic-sing-box-ui/internal/clash"
	"github.com/CoOre/keenetic-sing-box-ui/internal/cmdrun"
	"github.com/CoOre/keenetic-sing-box-ui/internal/config"
	"github.com/CoOre/keenetic-sing-box-ui/internal/lists"
	"github.com/CoOre/keenetic-sing-box-ui/internal/resolve"
	"github.com/CoOre/keenetic-sing-box-ui/internal/servers"
	"github.com/CoOre/keenetic-sing-box-ui/internal/settings"
	"github.com/CoOre/keenetic-sing-box-ui/internal/share"
	"github.com/CoOre/keenetic-sing-box-ui/internal/singbox"
	"github.com/CoOre/keenetic-sing-box-ui/internal/subs"
	"github.com/CoOre/keenetic-sing-box-ui/internal/system"
	"github.com/CoOre/keenetic-sing-box-ui/internal/trace"
	"github.com/CoOre/keenetic-sing-box-ui/internal/transparent"
	"github.com/CoOre/keenetic-sing-box-ui/internal/update"
)

type Firewall interface {
	trace.FirewallProbe
	Up(context.Context, transparent.Config) error
	Clean(context.Context) error
	DropDNSIntercept(context.Context)
}

type Deps struct {
	PanelBuild  string
	ConfigMu    sync.Mutex // serializes configuration changes and activation across API and background writers
	Paths       system.Paths
	Detector    *system.Detector
	Service     *singbox.Service
	Opkg        *singbox.Opkg
	Github      *singbox.Github
	Config      *config.Store
	Custom      *config.CustomStore // custom.json merged into every generated config
	Checker     *config.Checker
	LogPath     string
	ClashAddr   string // sing-box clash_api external_controller, e.g. 127.0.0.1:9090
	ClashSecret string // injected as Bearer toward the Clash API
	Servers     *servers.Store
	Settings    *settings.Store
	Firewall    Firewall
	Lists       *lists.Store
	ListRunner  *lists.Runner
	Resolver    *resolve.Resolver
	Update      *update.Manager
	Backup      *backup.Manager
	Subs        *subs.Store
	SubRunner   *subs.Runner
}

// Register mounts all /api/* routes on mux behind RequireAuth + RequireCSRF.
// Login/logout are mounted separately by the caller.
func Register(mux *http.ServeMux, a *auth.Authenticator, d *Deps) {
	h := &handlers{d: d}

	protect := func(handler http.Handler) http.Handler {
		return a.RequireAuth(a.RequireCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead && !strings.HasPrefix(r.URL.Path, "/api/diag/") {
				d.ConfigMu.Lock()
				defer d.ConfigMu.Unlock()
			}
			handler.ServeHTTP(w, r)
		})))
	}

	if d.Settings != nil && d.Servers != nil {
		h.registerMCP(mux, a)
	}
	mux.Handle("GET /api/system", protect(http.HandlerFunc(h.system)))
	mux.Handle("GET /api/install/status", protect(http.HandlerFunc(h.installStatus)))
	mux.Handle("POST /api/install", protect(http.HandlerFunc(h.install)))
	mux.Handle("POST /api/service/{action}", protect(http.HandlerFunc(h.serviceAction)))
	mux.Handle("GET /api/config", protect(http.HandlerFunc(h.configRead)))
	mux.Handle("PUT /api/config", protect(http.HandlerFunc(h.configWrite)))
	mux.Handle("POST /api/config/check", protect(http.HandlerFunc(h.configCheck)))
	mux.Handle("GET /api/config/backups", protect(http.HandlerFunc(h.configBackups)))
	mux.Handle("GET /api/config/backups/{name}", protect(http.HandlerFunc(h.configBackupRead)))
	if d.Custom != nil && d.Servers != nil {
		mux.Handle("GET /api/config/custom", protect(http.HandlerFunc(h.customRead)))
		mux.Handle("POST /api/config/custom/check", protect(http.HandlerFunc(h.customCheck)))
		mux.Handle("PUT /api/config/custom", protect(http.HandlerFunc(h.customWrite)))
	}
	mux.Handle("GET /api/logs", protect(http.HandlerFunc(h.logs)))
	mux.Handle("GET /api/diag/net", protect(http.HandlerFunc(h.diagNet)))
	if d.Checker != nil && d.Servers != nil && d.Service != nil && d.Config != nil {
		mux.Handle("POST /api/diag/config-report", protect(http.HandlerFunc(h.configReport)))
	}
	mux.Handle("POST /api/diag/exec", protect(http.HandlerFunc(h.diagExec)))
	mux.Handle("POST /api/diag/trace", protect(http.HandlerFunc(h.diagTrace)))
	mux.Handle("POST /api/diag/mtu", protect(http.HandlerFunc(h.diagMTU)))
	mux.Handle("POST /api/diag/mtu/clamp", protect(http.HandlerFunc(h.diagMTUClamp)))
	mux.Handle("DELETE /api/diag/mtu/clamp", protect(http.HandlerFunc(h.diagMTUClampClear)))

	if d.Servers != nil {
		mux.Handle("POST /api/servers/parse", protect(http.HandlerFunc(h.serversParse)))
		mux.Handle("GET /api/servers", protect(http.HandlerFunc(h.serversList)))
		mux.Handle("POST /api/servers", protect(http.HandlerFunc(h.serversSave)))
		mux.Handle("DELETE /api/servers/{id}", protect(http.HandlerFunc(h.serversDelete)))
		mux.Handle("POST /api/servers/apply", protect(http.HandlerFunc(h.serversApply)))
		mux.Handle("POST /api/servers/primary", protect(http.HandlerFunc(h.serversPrimary)))
		mux.Handle("POST /api/chains", protect(http.HandlerFunc(h.chainsSave)))
		mux.Handle("DELETE /api/chains/{id}", protect(http.HandlerFunc(h.chainsDelete)))
	}

	if d.Settings != nil {
		mux.Handle("GET /api/settings", protect(http.HandlerFunc(h.settingsGet)))
		mux.Handle("PUT /api/settings", protect(http.HandlerFunc(h.settingsSave)))
		mux.Handle("GET /api/urltest", protect(http.HandlerFunc(h.urlTestGet)))
		mux.Handle("PUT /api/urltest", protect(http.HandlerFunc(h.urlTestSave)))
		mux.Handle("GET /api/dns", protect(http.HandlerFunc(h.dnsGet)))
		mux.Handle("PUT /api/dns", protect(http.HandlerFunc(h.dnsSave)))
		mux.Handle("POST /api/dns/lookup", protect(http.HandlerFunc(h.dnsLookup)))
	}

	if d.Update != nil {
		mux.Handle("GET /api/update/status", protect(http.HandlerFunc(h.updateStatus)))
		mux.Handle("POST /api/update/check", protect(http.HandlerFunc(h.updateCheck)))
		mux.Handle("POST /api/update/apply", protect(http.HandlerFunc(h.updateApply)))
		mux.Handle("GET /api/update/changelog", protect(http.HandlerFunc(h.updateChangelog)))
	}

	if d.Backup != nil {
		mux.Handle("GET /api/backup/export", protect(http.HandlerFunc(h.backupExport)))
		mux.Handle("POST /api/backup/import", protect(http.HandlerFunc(h.backupImport)))
	}

	if d.Subs != nil && d.SubRunner != nil && d.Servers != nil {
		mux.Handle("GET /api/subs", protect(http.HandlerFunc(h.subsList)))
		mux.Handle("POST /api/subs", protect(http.HandlerFunc(h.subsAdd)))
		mux.Handle("PUT /api/subs/{id}", protect(http.HandlerFunc(h.subsUpdate)))
		mux.Handle("DELETE /api/subs/{id}", protect(http.HandlerFunc(h.subsDelete)))
		mux.Handle("POST /api/subs/{id}/refresh", protect(http.HandlerFunc(h.subsRefresh)))
		// Background refreshes rebuild the config the same way the button does.
		d.SubRunner.OnChanged = func(ctx context.Context) {
			if res, applyErr := h.subsAutoApply(ctx); applyErr != "" {
				slog.Warn("subs: auto-apply failed", "err", applyErr)
			} else if res != nil {
				slog.Info("subs: auto-applied", "servers", res.Servers, "applied", res.Applied)
			}
		}
	}

	mux.Handle("GET /api/transparent/policies", protect(http.HandlerFunc(h.transparentPolicies)))

	if d.Lists != nil {
		mux.Handle("GET /api/lists", protect(http.HandlerFunc(h.listsList)))
		mux.Handle("POST /api/lists", protect(http.HandlerFunc(h.listsAdd)))
		mux.Handle("DELETE /api/lists/{id}", protect(http.HandlerFunc(h.listsDelete)))
		mux.Handle("POST /api/lists/refresh", protect(http.HandlerFunc(h.listsRefreshAll)))
		mux.Handle("POST /api/lists/{id}/refresh", protect(http.HandlerFunc(h.listsRefreshOne)))
	}

	if d.ClashAddr != "" {
		if cp, err := clash.New(d.ClashAddr, d.ClashSecret, "/api/clash"); err == nil {
			// All methods; the Clash API uses GET/PUT/DELETE. CSRF still
			// applies to mutating methods via RequireCSRF.
			mux.Handle("/api/clash/", protect(cp))
			mux.Handle("GET /api/clash/proxies/{tag}/delay", protect(h.delayWithAppliedURL(cp)))
		}
	}
}

type handlers struct{ d *Deps }

func (h *handlers) system(w http.ResponseWriter, r *http.Request) {
	info, err := h.d.Detector.Detect(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

type installStatusResp struct {
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
	Entware   bool   `json:"entware"`
	// MinVersion is the oldest supported sing-box; Outdated flags an
	// installed binary below it (the UI asks to update).
	MinVersion string `json:"min_version"`
	Outdated   bool   `json:"outdated,omitempty"`
}

func (h *handlers) installStatus(w http.ResponseWriter, r *http.Request) {
	info, err := h.d.Detector.Detect(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	resp := installStatusResp{Entware: info.Entware != nil, MinVersion: singbox.MinVersion}
	if info.SingBox != nil {
		resp.Installed = true
		resp.Path = info.SingBox.Path
		resp.Version = info.SingBox.Version
		resp.Outdated = update.SingBoxOutdated(info.SingBox.Version)
	}
	writeJSON(w, http.StatusOK, resp)
}

type installReq struct {
	Source  string `json:"source"`
	Version string `json:"version,omitempty"`
	Arch    string `json:"arch,omitempty"`
}

type installResp struct {
	Source           string                   `json:"source"`
	Version          string                   `json:"version,omitempty"`
	Opkg             *singbox.OpkgResult      `json:"opkg,omitempty"`
	Bootstrap        *singbox.BootstrapResult `json:"bootstrap,omitempty"`
	ConfigRegnerated bool                     `json:"config_regenerated,omitempty"`
	ConfigBackup     string                   `json:"config_backup,omitempty"`
	Warning          string                   `json:"warning,omitempty"`
}

func (h *handlers) install(w http.ResponseWriter, r *http.Request) {
	var req installReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	switch req.Source {
	case "opkg":
		if h.d.Opkg == nil {
			writeErr(w, http.StatusConflict, errors.New("opkg not configured"))
			return
		}
		res, err := h.d.Opkg.Install(r.Context(), "sing-box")
		out := installResp{Source: "opkg", Opkg: &res}
		if err != nil {
			writeJSON(w, http.StatusBadGateway, errorEnvelope{Error: err.Error(), Data: out})
			return
		}
		bs, err := singbox.Bootstrap(h.bootstrapPaths())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errorEnvelope{Error: "bootstrap: " + err.Error(), Data: out})
			return
		}
		out.Bootstrap = &bs
		h.repairInvalidConfig(r, &out)
		// Entware's package often lags behind; flag a version below the
		// supported minimum so the UI can offer the GitHub build instead.
		if info, derr := h.d.Detector.Detect(r.Context()); derr == nil && info.SingBox != nil &&
			update.SingBoxOutdated(info.SingBox.Version) {
			out.Version = info.SingBox.Version
			out.Warning = fmt.Sprintf("opkg установил sing-box %s — нужна версия %s или новее. Установите из GitHub.",
				info.SingBox.Version, singbox.MinVersion)
		}
		writeJSON(w, http.StatusOK, out)
	case "github":
		arch := req.Arch
		if arch == "" {
			arch = runtime.GOARCH
		}
		asset, err := h.d.Github.ResolveLatest(r.Context(), "", arch)
		if err != nil {
			writeErr(w, http.StatusBadGateway, fmt.Errorf("resolve: %w", err))
			return
		}
		if err := h.d.Github.Install(r.Context(), asset); err != nil {
			writeErr(w, http.StatusBadGateway, fmt.Errorf("download: %w", err))
			return
		}
		bs, err := singbox.Bootstrap(h.bootstrapPaths())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Errorf("bootstrap: %w", err))
			return
		}
		out := installResp{Source: "github", Version: asset.Version, Bootstrap: &bs}
		h.repairInvalidConfig(r, &out)
		writeJSON(w, http.StatusOK, out)
	default:
		writeErr(w, http.StatusBadRequest, fmt.Errorf("unknown source %q (want opkg|github)", req.Source))
	}
}

// repairInvalidConfig runs `sing-box check` against the current config and,
// if it fails (e.g. a config generated by an older UI version that predates a
// sing-box schema change), backs it up and writes a fresh default. The
// existing Clash secret is preserved so the reverse proxy keeps working. A
// config that passes check — including a user's working config — is left
// untouched.
func (h *handlers) repairInvalidConfig(r *http.Request, out *installResp) {
	if h.d.Checker == nil || h.d.Config == nil {
		return
	}
	cr, err := h.d.Checker.Check(r.Context(), h.d.Paths.SingBoxConfig)
	if err != nil || cr.OK {
		return // can't check, or config is already valid → leave it alone
	}

	_, secret := resolveClashFromFile(h.d.Paths.SingBoxConfig, h.d.ClashSecret)
	body, err := config.DefaultConfig(config.DefaultOptions{
		LogPath:     h.d.Paths.SingBoxLog,
		CachePath:   h.d.Paths.SingBoxCache,
		ClashAddr:   h.d.ClashAddr,
		ClashSecret: secret,
	})
	if err != nil {
		return
	}
	bk, err := h.d.Config.Write(body)
	if err != nil {
		return
	}
	out.ConfigRegnerated = true
	out.ConfigBackup = bk.Path
}

// resolveClashFromFile extracts the Clash external_controller and secret from
// an existing sing-box config, falling back to defaults. Used to preserve the
// secret when regenerating a broken config.
func resolveClashFromFile(path, fallbackSecret string) (addr, secret string) {
	addr = "127.0.0.1:9090"
	secret = fallbackSecret
	body, err := os.ReadFile(path)
	if err != nil {
		return addr, secret
	}
	var cfg struct {
		Experimental struct {
			ClashAPI struct {
				ExternalController string `json:"external_controller"`
				Secret             string `json:"secret"`
			} `json:"clash_api"`
		} `json:"experimental"`
	}
	if json.Unmarshal(body, &cfg) != nil {
		return addr, secret
	}
	if c := cfg.Experimental.ClashAPI.ExternalController; c != "" {
		addr = c
	}
	if s := cfg.Experimental.ClashAPI.Secret; s != "" {
		secret = s
	}
	return addr, secret
}

func (h *handlers) bootstrapPaths() singbox.BootstrapPaths {
	return singbox.BootstrapPaths{
		ConfigPath: h.d.Paths.SingBoxConfig,
		InitPath:   h.d.Paths.SingBoxInit,
		LogPath:    h.d.Paths.SingBoxLog,
		CacheDir:   filepath.Dir(h.d.Paths.SingBoxCache),
	}
}

type serviceResp struct {
	Action  string               `json:"action"`
	Result  singbox.ActionResult `json:"result"`
	Enabled bool                 `json:"enabled"`
}

func (h *handlers) serviceAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	switch action {
	case "enable":
		if err := h.d.Service.Enable(); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"action": "enable", "enabled": true})
		return
	case "disable":
		if err := h.d.Service.Disable(); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		// Stop capturing traffic once the service is no longer managed.
		h.syncFirewall(r.Context(), "stop")
		writeJSON(w, http.StatusOK, map[string]any{"action": "disable", "enabled": false})
		return
	}
	a := singbox.Action(action)
	if !a.Valid() {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid action %q", action))
		return
	}
	res, err := h.d.Service.Do(r.Context(), a)
	if err != nil {
		// The init script only surfaces an exit code; the real reason a
		// start/restart failed is almost always a bad config. Run
		// `sing-box check` and the log tail so the UI can show what and why.
		diag := h.startDiagnostics(r, a)
		writeJSON(w, http.StatusBadGateway, serviceErrorEnvelope{
			Error:  err.Error(),
			Result: res,
			Check:  diag.check,
			Log:    diag.log,
		})
		return
	}
	h.syncFirewall(r.Context(), action)
	enabled, _ := h.d.Service.IsEnabled()
	writeJSON(w, http.StatusOK, serviceResp{Action: action, Result: res, Enabled: enabled})
}

// syncFirewall keeps the transparent-proxy firewall in step with the service
// lifecycle: install rules when the service comes up in a transparent mode,
// tear them down when it stops — so traffic is never captured toward a dead
// listener. No-op when no firewall engine or settings are configured.
func (h *handlers) syncFirewall(ctx context.Context, action string) {
	if h.d.Firewall == nil || h.d.Settings == nil {
		return
	}
	switch action {
	case "start", "restart":
		s, err := h.d.Settings.Get()
		if err != nil {
			return
		}
		var lCIDRs []string
		if h.d.Lists != nil {
			_, lCIDRs, _ = h.d.Lists.MergedEntries()
		}
		cfg := transparentConfigFromSettings(s, lCIDRs)
		if cfg.Mode == transparent.ModeOff {
			_ = h.d.Firewall.Clean(ctx)
			return
		}
		_ = h.d.Firewall.Up(ctx, cfg)
		// Populate the route ipset with resolved domain IPs. Async + detached
		// context: DNS lookups must not block (or be cancelled with) the HTTP
		// response, and the resolver's own tick is the steady-state path.
		if h.d.Resolver != nil {
			go h.d.Resolver.Refresh(context.WithoutCancel(ctx))
		}
	case "stop":
		_ = h.d.Firewall.Clean(ctx)
	}
}

type serviceErrorEnvelope struct {
	Error  string               `json:"error"`
	Result singbox.ActionResult `json:"result"`
	Check  *config.CheckResult  `json:"check,omitempty"`
	Log    []string             `json:"log,omitempty"`
}

type startDiag struct {
	check *config.CheckResult
	log   []string
}

// startDiagnostics gathers the likely cause of a failed start/restart:
// the config validation result and the tail of the sing-box log.
func (h *handlers) startDiagnostics(r *http.Request, a singbox.Action) startDiag {
	var d startDiag
	if a != singbox.ActionStart && a != singbox.ActionRestart {
		return d
	}
	if h.d.Checker != nil {
		if cr, err := h.d.Checker.Check(r.Context(), h.d.Paths.SingBoxConfig); err == nil {
			d.check = &cr
		}
	}
	if lines, err := tailLines(h.d.LogPath, 40); err == nil && len(lines) > 0 {
		d.log = lines
	}
	return d
}

func (h *handlers) configRead(w http.ResponseWriter, r *http.Request) {
	body, err := h.d.Config.Read()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (h *handlers) configWrite(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20)) // 4 MiB
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	bk, err := h.d.Config.Write(body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backup": bk})
}

func (h *handlers) configCheck(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	var res config.CheckResult
	var err error
	if len(body) > 0 {
		res, err = h.d.Checker.CheckContent(r.Context(), body)
	} else {
		res, err = h.d.Checker.Check(r.Context(), h.d.Paths.SingBoxConfig)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handlers) configBackups(w http.ResponseWriter, r *http.Request) {
	metas, err := h.d.Config.ListBackupMeta()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if metas == nil {
		metas = []config.BackupMeta{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": metas})
}

func (h *handlers) configBackupRead(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	body, err := h.d.Config.ReadBackup(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// --- custom.json: user additions merged into the generated config ---

type customReq struct {
	Content string `json:"content"`
	Restart bool   `json:"restart"`
}

func (h *handlers) customRead(w http.ResponseWriter, r *http.Request) {
	body, err := h.d.Custom.Read()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"content": string(body),
		"exists":  body != nil,
		"path":    h.d.Custom.Path,
	})
}

// customCheck validates proposed custom.json content against the config it
// would produce, without saving anything.
func (h *handlers) customCheck(w http.ResponseWriter, r *http.Request) {
	var req customReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	resp := serversApplyResp{}
	b, status, err := h.buildConfig([]byte(req.Content))
	if err != nil {
		if status != http.StatusBadRequest {
			writeErr(w, status, err)
			return
		}
		var se *config.SyntaxError
		errors.As(err, &se)
		resp.Syntax = se
		resp.Check = config.CheckResult{Errors: []string{err.Error()}}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	resp.Servers = b.servers
	check, warnings := h.validateConfig(r.Context(), b.body)
	resp.Check = check
	resp.Warnings = append(b.warnings, warnings...)
	writeJSON(w, http.StatusOK, resp)
}

// customWrite validates, saves custom.json and applies the resulting config
// (restarting sing-box when asked). Nothing is saved if validation fails.
func (h *handlers) customWrite(w http.ResponseWriter, r *http.Request) {
	var req customReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	resp, status, err := h.applyConfig(r.Context(), req.Restart, []byte(req.Content))
	if err != nil {
		writeErr(w, status, err)
		return
	}
	writeJSON(w, status, resp)
}

// backupExport streams a tar.gz archive of the full state: sing-box config +
// the UI's own stores (credentials, servers, settings, lists, TLS keypair).
// The archive contains secrets — it is served only behind auth, like
// everything else under /api.
func (h *handlers) backupExport(w http.ResponseWriter, r *http.Request) {
	name := "keenetic-sing-box-backup-" + time.Now().UTC().Format("20060102-150405") + ".tar.gz"
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	// Errors past this point can't change the response status; the client
	// sees a truncated download instead.
	_ = h.d.Backup.Export(w)
}

type backupImportResp struct {
	backup.Result
	SingBoxRestarted bool `json:"singbox_restarted"`
	UIRestarting     bool `json:"ui_restarting"`
}

// backupImport restores a previously exported archive: validates and writes
// the files, restarts sing-box on the imported config, re-syncs the firewall,
// and — when the UI's own config was in the archive — schedules a detached
// self-restart so the imported credentials/listeners take effect.
func (h *handlers) backupImport(w http.ResponseWriter, r *http.Request) {
	res, err := h.d.Backup.Import(http.MaxBytesReader(w, r.Body, 33<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	resp := backupImportResp{Result: res}

	// Apply the imported sing-box config: restart the service if installed,
	// then re-drive the firewall from the imported settings (mode/ports/CIDRs
	// may all have changed).
	if _, statErr := os.Stat(h.d.Paths.SingBoxBin); statErr == nil {
		if _, rerr := h.d.Service.Do(r.Context(), singbox.ActionRestart); rerr == nil {
			resp.SingBoxRestarted = true
		}
	}
	h.syncFirewall(r.Context(), "restart")

	if res.UIRestartNeeded && h.d.Update != nil {
		if rerr := h.d.Update.ScheduleSelfRestart(); rerr == nil {
			resp.UIRestarting = true
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *handlers) diagNet(w http.ResponseWriter, r *http.Request) {
	report := system.NetDiagnostics(r.Context(), cmdrun.OS{})
	writeJSON(w, http.StatusOK, report)
}

type diagExecReq struct {
	Action string   `json:"action"`
	Args   []string `json:"args"`
}

// diagExec runs one whitelisted action (opkg/iptables/ipset/ip/sh) for the
// transparent-proxy PoC. Whitelisted in system.RunAction; not arbitrary.
func (h *handlers) diagExec(w http.ResponseWriter, r *http.Request) {
	var req diagExecReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	step, ok := system.RunAction(r.Context(), cmdrun.OS{}, req.Action, req.Args)
	if !ok {
		writeErr(w, http.StatusForbidden, errors.New(step.Err))
		return
	}
	writeJSON(w, http.StatusOK, step)
}

type diagTraceReq struct {
	Target string `json:"target"`
}

// diagTrace runs the route trace for one domain/IP: resolution, rule-source
// attribution, live ipset membership, conntrack flows and the current
// outbound — the "why does this site (not) go through the proxy" answer.
func (h *handlers) diagTrace(w http.ResponseWriter, r *http.Request) {
	var req diagTraceReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	rep, err := h.traceRoute(r.Context(), req.Target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (h *handlers) traceRoute(ctx context.Context, target string) (*trace.Report, error) {
	st := settings.Defaults()
	if h.d.Settings != nil {
		if s, err := h.d.Settings.Get(); err == nil {
			st = s
		}
	}
	var srcs []*lists.Source
	var listCIDRs []string
	if h.d.Lists != nil {
		srcs, _ = h.d.Lists.List()
		_, listCIDRs, _ = h.d.Lists.MergedEntries()
	}
	t := &trace.Tracer{
		Settings:     st,
		Sources:      srcs,
		Engine:       h.d.Firewall,
		EngineConfig: transparentConfigFromSettings(st, listCIDRs),
		LookupIP:     resolve.LookupFor(st),
		ClashAddr:    h.d.ClashAddr,
		ClashSecret:  h.d.ClashSecret,
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return t.Run(ctx, target)
}

// serverIPv4 returns the IPv4 address of the configured proxy server (the tunnel
// endpoint), resolving a hostname if necessary. Used to probe/clamp the path MTU
// to the server.
func (h *handlers) serverIPv4() (string, error) {
	if h.d.Servers == nil {
		return "", errors.New("no servers configured")
	}
	list, err := h.d.Servers.List()
	if err != nil {
		return "", err
	}
	var host string
	for _, e := range list {
		if e.Server.Server != "" {
			host = e.Server.Server
			break
		}
	}
	if host == "" {
		return "", errors.New("no server configured")
	}
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			return v4.String(), nil
		}
		return "", fmt.Errorf("server %q is not IPv4", host)
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", host, err)
	}
	for _, ip := range ips {
		if v4 := ip.To4(); v4 != nil {
			return v4.String(), nil
		}
	}
	return "", fmt.Errorf("no IPv4 for %q", host)
}

// diagMTU probes the path MTU to the proxy server (ICMP + DF binary search) and
// returns it plus the recommended TCP MSS.
func (h *handlers) diagMTU(w http.ResponseWriter, r *http.Request) {
	ip, err := h.serverIPv4()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	res, err := system.ProbeMTU(ctx, ip)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type mtuClampReq struct {
	MSS int `json:"mss"`
}

// diagMTUClamp installs a TCP MSS clamp toward the proxy server (non-persistent).
func (h *handlers) diagMTUClamp(w http.ResponseWriter, r *http.Request) {
	var req mtuClampReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.MSS < 500 || req.MSS > 1460 {
		writeErr(w, http.StatusBadRequest, errors.New("mss out of range (500–1460)"))
		return
	}
	ip, err := h.serverIPv4()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := system.SetMSSClamp(r.Context(), cmdrun.OS{}, ip, req.MSS); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ip": ip, "mss": req.MSS, "applied": true})
}

// diagMTUClampClear removes the MSS clamp.
func (h *handlers) diagMTUClampClear(w http.ResponseWriter, r *http.Request) {
	system.ClearMSSClamp(r.Context(), cmdrun.OS{})
	writeJSON(w, http.StatusOK, map[string]any{"cleared": true})
}

type logsResp struct {
	Path  string   `json:"path"`
	Lines []string `json:"lines"`
}

func (h *handlers) logs(w http.ResponseWriter, r *http.Request) {
	tail := 200
	if v := r.URL.Query().Get("tail"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 10000 {
			tail = n
		}
	}
	lines, err := tailLines(h.d.LogPath, tail)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeJSON(w, http.StatusOK, logsResp{Path: h.d.LogPath, Lines: []string{}})
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if lines == nil {
		lines = []string{}
	}
	writeJSON(w, http.StatusOK, logsResp{Path: h.d.LogPath, Lines: lines})
}

// --- settings (inbound mode etc.) ---

func (h *handlers) settingsGet(w http.ResponseWriter, r *http.Request) {
	s, err := h.d.Settings.Get()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (h *handlers) settingsSave(w http.ResponseWriter, r *http.Request) {
	// Decode over the currently stored settings so a client built against an
	// older schema (omitting newer fields, e.g. the auto-update toggles)
	// doesn't silently reset them to zero values.
	in, err := h.d.Settings.Get()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	// RouteCIDR/RouteDomains can legitimately hold a few hundred to a few
	// thousand manually-curated entries (a 240-CIDR list alone is ~4 KiB), so
	// the old 4 KiB cap rejected real saves with "request body too large".
	stored := in
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	// Dedicated editors own DNS and URLTest. Ignore stale copies from other
	// screens, but re-check DNS against a changed inbound port.
	in.URLTest = stored.URLTest
	in.DNS = stored.DNS
	if err := in.DNS.Validate(in.InboundPort); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	saved, err := h.d.Settings.Save(in)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

// --- DNS ---

func (h *handlers) dnsGet(w http.ResponseWriter, r *http.Request) {
	s, err := h.d.Settings.Get()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"dns":          s.DNS,
		"presets":      config.DNSPresets,
		"inbound_mode": s.InboundMode,
	})
}

// dnsSave replaces the DNS options (validated). Like the other settings it
// takes effect on the next Apply (config rebuild + restart + firewall).
func (h *handlers) dnsSave(w http.ResponseWriter, r *http.Request) {
	var in config.DNSOptions
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s, err := h.d.Settings.Get()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if err := in.Validate(s.InboundPort); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.DNS = in
	saved, err := h.d.Settings.Save(s)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dns": saved.DNS})
}

type dnsLookupReq struct {
	Domain string `json:"domain"`
}

type dnsLookupResp struct {
	IPs   []string `json:"ips"`
	MS    int64    `json:"ms"`
	Error string   `json:"error,omitempty"`
	// Chain is which chain resolves the domain ("Основной DNS", "Заблокированные
	// сайты", "Правило N"); Servers is that chain probed server by server.
	Chain   string            `json:"chain"`
	Servers []dnsLookupServer `json:"servers"`
}

type dnsLookupServer struct {
	Tag     string   `json:"tag"`
	Address string   `json:"address"`
	Proxy   bool     `json:"proxy"`
	IPs     []string `json:"ips"`
	MS      int64    `json:"ms"`
	// Status: ok | blocked (0.0.0.0 sinkhole) | nxdomain | error | not_applied
	// (the running config predates this server — apply first).
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	// Used marks the server whose answer the chain returns: the first one
	// (in failover order) that gave a real answer.
	Used bool `json:"used"`
}

// dnsLookup resolves a domain through sing-box's dns-in for the "Проверить"
// button: the answer clients get (full chain, cache included), plus each
// server of the matching chain asked individually via its probe port — so
// the UI can show which server answered and how the backups are doing.
func (h *handlers) dnsLookup(w http.ResponseWriter, r *http.Request) {
	var req dnsLookupReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	host := strings.TrimSpace(req.Domain)
	if host == "" {
		writeErr(w, http.StatusBadRequest, errors.New("domain is required"))
		return
	}
	s, err := h.d.Settings.Get()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	var listDomains []string
	if h.d.Lists != nil {
		listDomains, _, _ = h.d.Lists.MergedEntries()
	}
	chainName, chain := s.DNS.ChainFor(host, append(append([]string{}, s.RouteDomains...), listDomains...))
	var probePorts map[string]int
	if body, rerr := os.ReadFile(h.d.Paths.SingBoxConfig); rerr == nil {
		probePorts = config.DNSProbePorts(body)
	}

	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	resp := dnsLookupResp{IPs: []string{}, Chain: chainName, Servers: make([]dnsLookupServer, len(chain))}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		start := time.Now()
		ips, lerr := resolve.SingBoxResolver(s.DNS.Port).LookupIP(ctx, "ip4", host)
		resp.MS = time.Since(start).Milliseconds()
		resp.Error = lookupErrText(lerr)
		for _, ip := range ips {
			resp.IPs = append(resp.IPs, ip.String())
		}
	}()
	for i, tag := range chain {
		srv := dnsLookupServer{Tag: tag, Address: config.DNSLocalTag, IPs: []string{}}
		for _, d := range s.DNS.Servers {
			if d.Tag == tag {
				srv.Address, srv.Proxy = d.Address, d.Detour == config.OutboundProxyTag
			}
		}
		port, ok := probePorts[tag]
		if !ok {
			srv.Status = "not_applied"
			resp.Servers[i] = srv
			continue
		}
		wg.Add(1)
		go func(i int, srv dnsLookupServer) {
			defer wg.Done()
			start := time.Now()
			ips, lerr := resolve.SingBoxProbeResolver(s.DNS.Port, port).LookupIP(ctx, "ip4", host)
			srv.MS = time.Since(start).Milliseconds()
			srv.Status = "ok"
			var dnsErr *net.DNSError
			switch {
			case errors.As(lerr, &dnsErr) && dnsErr.IsNotFound:
				srv.Status = "nxdomain"
			case lerr != nil:
				srv.Status, srv.Error = "error", lookupErrText(lerr)
			default:
				sinkhole := true
				for _, ip := range ips {
					srv.IPs = append(srv.IPs, ip.String())
					if !ip.IsUnspecified() && !ip.IsLoopback() {
						sinkhole = false
					}
				}
				if sinkhole {
					srv.Status = "blocked"
				}
			}
			resp.Servers[i] = srv
		}(i, srv)
	}
	wg.Wait()
	for i := range resp.Servers {
		if st := resp.Servers[i].Status; st == "ok" || st == "blocked" || st == "nxdomain" {
			resp.Servers[i].Used = true
			break
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// lookupErrText renders a Go resolver error for the UI. The stdlib message
// names the system resolver ("on 127.0.0.1:53"), not dns-in, so it misleads.
func lookupErrText(err error) string {
	var dnsErr *net.DNSError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return "домен не существует (NXDOMAIN)"
	case errors.As(err, &dnsErr) && dnsErr.IsTimeout:
		return "нет ответа (таймаут)"
	case strings.Contains(err.Error(), "connection refused"):
		return "sing-box не отвечает — он запущен?"
	case errors.As(err, &dnsErr):
		return dnsErr.Err
	}
	return err.Error()
}

// transparentPolicies lists the router's Keenetic routing policies (via RCI) so
// the UI can offer one to bind transparent proxying to. Empty if RCI is
// unreachable (e.g. running off-router in dev).
func (h *handlers) transparentPolicies(w http.ResponseWriter, r *http.Request) {
	pols := transparent.ListPolicies(r.Context())
	if pols == nil {
		pols = []transparent.Policy{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"policies": pols})
}

// --- servers (form-based outbound management) ---

type parseReq struct {
	Link string `json:"link"`
}

func (h *handlers) serversParse(w http.ResponseWriter, r *http.Request) {
	var req parseReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s, err := share.ParseLink(req.Link)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (h *handlers) serversList(w http.ResponseWriter, r *http.Request) {
	st, err := h.d.Servers.Snapshot()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	tags := servers.Layout(st)
	views := make([]serverView, len(st.Servers))
	for i, e := range st.Servers {
		views[i] = serverView{Entry: e, Tag: tags.Servers[i], Primary: st.IsPrimary(e.ID)}
	}
	resp := serversListResp{
		Servers:      views,
		Chains:       chainViews(st, tags),
		MaxChainHops: servers.MaxChainHops,
	}
	// Live selector state is best-effort: sing-box may be stopped.
	if c := h.clashClient(); c != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
		defer cancel()
		if now, err := c.Now(ctx, config.OutboundProxyTag); err == nil {
			resp.Selected = now
			if now == config.OutboundAutoTag {
				resp.AutoNow, _ = c.Now(ctx, config.OutboundAutoTag)
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// serverView is a stored entry plus its outbound tag in the generated config,
// so the UI can match it against the live selector state, and whether it's
// the primary pick.
type serverView struct {
	servers.Entry
	Tag     string `json:"tag"`
	Primary bool   `json:"primary,omitempty"`
}

type serversListResp struct {
	Servers []serverView `json:"servers"`
	Chains  []chainView  `json:"chains"`
	// MaxChainHops is the chain length limit SaveChain enforces.
	MaxChainHops int `json:"max_chain_hops"`
	// Selected is where the "proxy" selector points right now (a server tag,
	// "auto" or "direct"); empty when sing-box/Clash API is unreachable.
	Selected string `json:"selected,omitempty"`
	// AutoNow is the server urltest picked, when Selected is "auto".
	AutoNow string `json:"auto_now,omitempty"`
}

// clashClient returns a direct Clash API client, or nil if none is configured.
func (h *handlers) clashClient() *clash.Client {
	if h.d.ClashAddr == "" {
		return nil
	}
	return &clash.Client{Addr: h.d.ClashAddr, Secret: h.d.ClashSecret}
}

type serversPrimaryReq struct {
	ID string `json:"id"` // empty = auto (fastest), or the sole server
}

type serversPrimaryResp struct {
	Selected  string `json:"selected"`
	Live      bool   `json:"live"`
	LiveError string `json:"live_error,omitempty"`
}

// serversPrimary marks a server as primary (or clears it for auto mode) and
// switches the running "proxy" selector to it right away. The flag is also
// what serversApply uses as the selector default, and re-asserts after a
// restart, since sing-box's cache_file would otherwise restore the old pick.
func (h *handlers) serversPrimary(w http.ResponseWriter, r *http.Request) {
	var req serversPrimaryReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	tags, err := h.d.Servers.SetPrimary(req.ID)
	if err != nil {
		// A broken chain isn't in the config: making it primary would silently
		// fall back to auto, so SetPrimary refuses it.
		code := http.StatusInternalServerError
		switch {
		case errors.Is(err, servers.ErrNotFound):
			code = http.StatusNotFound
		case errors.Is(err, servers.ErrChainBroken):
			code = http.StatusConflict
		}
		writeErr(w, code, err)
		return
	}
	// The same pick the next apply makes the selector default.
	target := config.DefaultPick(tags.Primary, tags.Servers, tags.Chains)
	if target == config.OutboundDirectTag {
		writeErr(w, http.StatusBadRequest, errors.New("нет серверов"))
		return
	}
	resp := serversPrimaryResp{Selected: target}
	if c := h.clashClient(); c == nil {
		resp.LiveError = "Clash API не настроен"
	} else if err := c.Select(r.Context(), config.OutboundProxyTag, target); err != nil {
		// Typically: sing-box stopped, or the server isn't applied yet.
		resp.LiveError = err.Error()
	} else {
		resp.Live = true
	}
	writeJSON(w, http.StatusOK, resp)
}

// reassertPrimary points the "proxy" selector back at the primary server after
// a restart. sing-box restores the last pick from cache_file over the config's
// default, so without this a primary chosen before Apply would be lost. The
// Clash API comes up a moment after the restart, hence the retries.
func (h *handlers) reassertPrimary(ctx context.Context, tag string) {
	c := h.clashClient()
	if c == nil || tag == "" {
		return
	}
	for range 20 {
		if err := c.Select(ctx, config.OutboundProxyTag, tag); err == nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (h *handlers) serversSave(w http.ResponseWriter, r *http.Request) {
	var e servers.Entry
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&e); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := e.Server.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	saved, err := h.d.Servers.Save(e)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

// deleteResp says what a deletion breaks: the primary server or chain, chains
// through a deleted server. With ?dry_run=1 nothing is deleted: the UI shows
// the warnings in its confirmation.
type deleteResp struct {
	Warnings []string `json:"warnings,omitempty"`
}

func dryRun(r *http.Request) bool { return r.URL.Query().Get("dry_run") == "1" }

func (h *handlers) serversDelete(w http.ResponseWriter, r *http.Request) {
	warnings, err := h.d.Servers.Delete(r.PathValue("id"), dryRun(r))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, deleteResp{Warnings: warnings})
}

type serversApplyReq struct {
	Restart bool `json:"restart"`
}

type serversApplyResp struct {
	Error         string                `json:"error,omitempty"`
	Check         config.CheckResult    `json:"check"`
	Applied       bool                  `json:"applied"`
	Backup        string                `json:"backup,omitempty"`
	Restart       *singbox.ActionResult `json:"restart,omitempty"`
	Servers       int                   `json:"servers"`
	FirewallMode  string                `json:"firewall_mode,omitempty"`
	FirewallError string                `json:"firewall_error,omitempty"`
	// Warnings are non-fatal: e.g. chains skipped for a missing hop server.
	Warnings     []string `json:"warnings,omitempty"`
	RestartError string   `json:"restart_error,omitempty"`
	// Syntax locates a JSON syntax error in custom.json, for the editor.
	Syntax *config.SyntaxError `json:"syntax_error,omitempty"`
}

// transparentConfigFromSettings maps persisted UI settings to a firewall
// Config. socks/tun modes map to ModeOff (the firewall is torn down).
// listCIDRs are CIDRs fetched from URL sources (matched at iptables level).
func transparentConfigFromSettings(s settings.Settings, listCIDRs []string) transparent.Config {
	mode := transparent.ModeOff
	switch s.InboundMode {
	case "tproxy":
		mode = transparent.ModeTProxy
	case "redirect":
		mode = transparent.ModeRedirect
	}
	return transparent.Config{
		Mode:         mode,
		TProxyPort:   s.InboundPort,
		RedirectPort: s.InboundPort,
		PolicyName:   s.PolicyName,
		ExtraExclude: s.ExcludeCIDR,
		UseConntrack: s.UseConntrack,
		// Static seed for the route ipset (redirect mode): manual RouteCIDR +
		// CIDRs from URL lists. The resolver folds in resolved domain IPs.
		RouteCIDR:       append(append([]string{}, s.RouteCIDR...), listCIDRs...),
		RejectCIDR:      s.RejectCIDR,
		DNSRedirectPort: s.DNSRedirectPort(),
	}
}

// serversApply assembles a sing-box config from the stored servers, validates
// it with `sing-box check`, and only writes it if valid. Optionally restarts.
func (h *handlers) serversApply(w http.ResponseWriter, r *http.Request) {
	var req serversApplyReq
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)

	resp, status, err := h.applyServers(r.Context(), req.Restart)
	if err != nil {
		writeErr(w, status, err)
		return
	}
	writeJSON(w, status, resp)
}

// applyServers is the body of serversApply, shared with the subscription
// auto-apply. Returns the HTTP status to report; a failed sing-box check is
// status 400 with a nil error (the details are in resp.Check).
func (h *handlers) applyServers(ctx context.Context, restart bool) (serversApplyResp, int, error) {
	return h.applyConfig(ctx, restart, nil)
}

// builtConfig is an assembled sing-box config (generated + custom.json) with
// what applyConfig needs to commit it.
type builtConfig struct {
	body       []byte
	primaryTag string
	st         settings.Settings
	listCIDRs  []string
	servers    int
	warnings   []string
}

// buildConfig assembles the config from the stores and merges custom into
// it. custom == nil means the stored custom.json. A broken custom.json is a
// 400 (a *config.SyntaxError when it doesn't parse).
func (h *handlers) buildConfig(custom []byte) (builtConfig, int, error) {
	st := settings.Defaults()
	if h.d.Settings != nil {
		var err error
		st, err = h.d.Settings.Get()
		if err != nil {
			return builtConfig{}, 500, err
		}
	}
	return h.buildWithSettings(st, custom)
}

func (h *handlers) buildWithSettings(st settings.Settings, custom []byte) (builtConfig, int, error) {
	state, err := h.d.Servers.Snapshot()
	if err != nil {
		return builtConfig{}, http.StatusInternalServerError, err
	}
	outs, primaryTag, warnings, err := buildOutbounds(state)
	if err != nil {
		return builtConfig{}, http.StatusBadRequest, err
	}

	// Cached URL-list entries: domains drive sing-box domain_suffix rules (the
	// stable selector for CDN-fronted services), CIDRs drive ip_cidr rules.
	var listDomains, listCIDRs []string
	if h.d.Lists != nil {
		listDomains, listCIDRs, err = h.d.Lists.MergedEntries()
		if err != nil {
			return builtConfig{}, 500, err
		}
	}
	body, err := config.Assemble(config.AssembleOptions{
		DefaultOptions: config.DefaultOptions{
			URLTest:     st.URLTest,
			LogPath:     h.d.Paths.SingBoxLog,
			CachePath:   h.d.Paths.SingBoxCache,
			ClashAddr:   h.d.ClashAddr,
			ClashSecret: h.d.ClashSecret,
		},
		InboundMode:       st.InboundMode,
		InboundPort:       st.InboundPort,
		Tun:               config.TunOptions{Stack: st.TunStack, MTU: st.TunMTU},
		RouteDomains:      st.RouteDomains,
		RouteCIDR:         st.RouteCIDR,
		ExtraRouteDomains: listDomains, // from URL lists, domain_suffix trie
		ExtraRouteCIDR:    listCIDRs,   // from URL lists, Patricia trie (~2 MB per 1000)
		Multiplex:         st.Multiplex,
		DefaultOutbound:   primaryTag,
		DNS:               st.DNS,
	}, outs)
	if err != nil {
		return builtConfig{}, http.StatusInternalServerError, err
	}

	if custom == nil && h.d.Custom != nil {
		if custom, err = h.d.Custom.Read(); err != nil {
			return builtConfig{}, http.StatusInternalServerError, fmt.Errorf("read custom.json: %w", err)
		}
	}
	body, overrides, err := config.MergeCustom(body, custom)
	if err != nil {
		return builtConfig{}, http.StatusBadRequest, err
	}
	for _, o := range overrides {
		warnings = append(warnings, "custom.json переопределяет "+o)
	}
	return builtConfig{
		body:       body,
		primaryTag: primaryTag,
		st:         st,
		listCIDRs:  listCIDRs,
		servers:    len(state.Servers),
		warnings:   warnings,
	}, http.StatusOK, nil
}

// listenProbe tries to bind addr; a variable so tests don't touch real ports.
var listenProbe = func(addr string) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return l.Close()
}

// validateConfig runs everything that can be known before sing-box starts:
// Lint (what `sing-box check` lets through), the listen ports and bound
// interfaces on this router, then `sing-box check` itself. Problems that
// would stop sing-box are errors; the rest are warnings.
func (h *handlers) validateConfig(ctx context.Context, body []byte) (config.CheckResult, []string) {
	errs := config.Lint(body)
	var warnings []string

	// Ports the running sing-box already holds are freed by the restart; any
	// other port must be bindable now, or `sing-box run` fails on it.
	var current []config.Listen
	if cur, err := h.d.Config.Read(); err == nil {
		current = config.InboundListens(cur)
	}
	for _, l := range config.InboundListens(body) {
		held := false
		for _, c := range current {
			if c.Overlaps(l) {
				held = true
				break
			}
		}
		if held {
			continue
		}
		if err := listenProbe(net.JoinHostPort(l.Addr, strconv.Itoa(l.Port))); err != nil {
			errs = append(errs, fmt.Sprintf("inbound %q: не удаётся занять %s:%d — %v", l.Tag, l.Addr, l.Port, err))
		}
	}
	for _, name := range config.BindInterfaces(body) {
		if _, err := net.InterfaceByName(name); err != nil {
			warnings = append(warnings, fmt.Sprintf("интерфейс %q сейчас не найден на роутере — соединения через него не пойдут", name))
		}
	}

	res := config.CheckResult{OK: len(errs) == 0, Errors: errs}
	if !res.OK {
		res.FailureStage = "предварительная проверка правил и портов"
	}
	if h.d.Checker != nil && len(errs) == 0 {
		cr, err := h.d.Checker.CheckContent(ctx, body)
		if err != nil {
			return config.CheckResult{Errors: []string{err.Error()}, FailureStage: "подготовка файла проверки"}, warnings
		}
		res = cr
	}
	return res, warnings
}

// applyConfig builds, validates and commits the config. custom == nil uses
// the stored custom.json; otherwise custom is the proposed content, saved
// only once the resulting config has passed validation.
func (h *handlers) applyConfig(ctx context.Context, restart bool, custom []byte) (serversApplyResp, int, error) {
	b, status, err := h.buildConfig(custom)
	if err != nil {
		var se *config.SyntaxError
		if errors.As(err, &se) || status == http.StatusBadRequest {
			return serversApplyResp{
				Error:  err.Error(),
				Check:  config.CheckResult{Errors: []string{err.Error()}},
				Syntax: se,
			}, http.StatusBadRequest, nil
		}
		return serversApplyResp{}, status, err
	}
	body := b.body

	resp := serversApplyResp{Servers: b.servers, Warnings: b.warnings}
	check, warnings := h.validateConfig(ctx, body)
	resp.Check = check
	resp.Warnings = append(resp.Warnings, warnings...)
	if !check.OK {
		resp.Error = strings.Join(check.Errors, "\n")
		return resp, http.StatusBadRequest, nil
	}
	if custom != nil {
		if err := h.d.Custom.Write(custom); err != nil {
			return resp, http.StatusInternalServerError, fmt.Errorf("save custom.json: %w", err)
		}
	}

	return h.activateBuilt(ctx, b, restart, resp)
}

func (h *handlers) activateBuilt(ctx context.Context, b builtConfig, restart bool, resp serversApplyResp) (serversApplyResp, int, error) {
	body, primaryTag, st, listCIDRs := b.body, b.primaryTag, b.st, b.listCIDRs
	bk, err := h.d.Config.Write(body)
	if err != nil {
		return resp, http.StatusInternalServerError, err
	}
	resp.Applied = true
	resp.Backup = bk.Path

	if restart && h.d.Service != nil {
		ar, rerr := h.d.Service.Do(ctx, singbox.ActionRestart)
		resp.Restart = &ar
		if rerr != nil {
			// Surface but don't fail the whole apply — config is already written.
			resp.Check.Stderr = rerr.Error()
			resp.RestartError = rerr.Error()
		} else if primaryTag != "" {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			go func() { defer cancel(); h.reassertPrimary(ctx, primaryTag) }()
		}
	}

	// Install or tear down the transparent-proxy firewall to match the mode.
	// Done after the restart so the TPROXY/redirect listener is up before rules
	// start handing it traffic. Failures are surfaced but don't void the apply
	// (the config and service are already in place).
	if h.d.Firewall != nil {
		fcfg := transparentConfigFromSettings(st, listCIDRs)
		var ferr error
		if fcfg.Mode == transparent.ModeOff {
			ferr = h.d.Firewall.Clean(ctx)
		} else {
			ferr = h.d.Firewall.Up(ctx, fcfg)
		}
		if ferr != nil {
			resp.FirewallError = ferr.Error()
		} else {
			resp.FirewallMode = fcfg.Mode
			// Seed the route ipset with resolved domain IPs (async + detached:
			// DNS must not block/cancel with the HTTP response).
			if h.d.Resolver != nil {
				go h.d.Resolver.Refresh(context.WithoutCancel(ctx))
			}
		}
	}
	if restart && resp.Restart != nil && resp.RestartError == "" && resp.FirewallError == "" {
		if err := h.recordActivation(b); err != nil {
			resp.Warnings = append(resp.Warnings, "Не удалось сохранить состояние для предпросмотра MCP")
		}
	}
	return resp, http.StatusOK, nil
}

// --- subscriptions ---

func (h *handlers) subsList(w http.ResponseWriter, r *http.Request) {
	list, err := h.d.Subs.List()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"subscriptions": list})
}

type subsReq struct {
	Name        string  `json:"name"`
	URL         string  `json:"url"`
	Interval    int     `json:"interval"`
	Enabled     *bool   `json:"enabled"`
	AutoApply   bool    `json:"auto_apply"`
	UserAgent   string  `json:"user_agent"`
	HWIDEnabled *bool   `json:"hwid_enabled"`
	HWID        *string `json:"hwid"`
}

func (req subsReq) applyHWID(sub *subs.Subscription) error {
	if req.HWIDEnabled != nil {
		sub.HWIDEnabled = *req.HWIDEnabled
	}
	if req.HWID != nil {
		sub.HWID = strings.TrimSpace(*req.HWID)
	}
	return subs.ValidateHWID(sub.HWID)
}

type subsRefreshResp struct {
	subs.Result
	Apply      *serversApplyResp `json:"apply,omitempty"`
	ApplyError string            `json:"apply_error,omitempty"`
}

// subsAdd stores a subscription and fetches it right away. A first fetch that
// fails drops the subscription again, so a mistyped URL doesn't linger.
func (h *handlers) subsAdd(w http.ResponseWriter, r *http.Request) {
	var req subsReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := subs.ValidateURL(req.URL); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	input := subs.Subscription{
		Name:      strings.TrimSpace(req.Name),
		URL:       strings.TrimSpace(req.URL),
		Interval:  req.Interval,
		Enabled:   true,
		AutoApply: req.AutoApply,
		UserAgent: strings.TrimSpace(req.UserAgent),
	}
	if err := req.applyHWID(&input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sub, err := h.d.Subs.Add(input)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	res, err := h.d.SubRunner.Refresh(r.Context(), sub.ID)
	if err != nil {
		_ = h.d.Subs.Delete(sub.ID)
		_, _ = h.d.Servers.DeleteSub(sub.ID, false)
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	h.writeRefresh(w, r, res)
}

func (h *handlers) subsUpdate(w http.ResponseWriter, r *http.Request) {
	var req subsReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := subs.ValidateURL(req.URL); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sub, err := h.d.Subs.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err := req.applyHWID(sub); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	newURL := strings.TrimSpace(req.URL)
	if newURL != sub.URL {
		sub.LastFetch = nil // fetch the new URL on the next tick
	}
	sub.Name = strings.TrimSpace(req.Name)
	sub.URL = newURL
	sub.Interval = req.Interval
	sub.AutoApply = req.AutoApply
	sub.UserAgent = strings.TrimSpace(req.UserAgent)
	if req.Enabled != nil {
		sub.Enabled = *req.Enabled
	}
	if err := h.d.Subs.Update(sub); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, sub)
}

// subsDelete removes the subscription together with its servers (see
// deleteResp for ?dry_run=1). The running config keeps them until the next
// apply.
func (h *handlers) subsDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var err error
	if dryRun(r) {
		_, err = h.d.Subs.Get(id)
	} else {
		err = h.d.Subs.Delete(id)
	}
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, subs.ErrNotFound) {
			code = http.StatusNotFound
		}
		writeErr(w, code, err)
		return
	}
	warnings, err := h.d.Servers.DeleteSub(id, dryRun(r))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, deleteResp{Warnings: warnings})
}

func (h *handlers) subsRefresh(w http.ResponseWriter, r *http.Request) {
	res, err := h.d.SubRunner.Refresh(r.Context(), r.PathValue("id"))
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, subs.ErrNotFound) {
			code = http.StatusNotFound
		}
		writeErr(w, code, err)
		return
	}
	h.writeRefresh(w, r, res)
}

func (h *handlers) writeRefresh(w http.ResponseWriter, r *http.Request, res subs.Result) {
	resp := subsRefreshResp{Result: res}
	if res.Changed && res.Sub != nil && res.Sub.AutoApply {
		resp.Apply, resp.ApplyError = h.subsAutoApply(r.Context())
	}
	writeJSON(w, http.StatusOK, resp)
}

// subsAutoApply rebuilds the config after a subscription changed the server
// set. Only while sing-box runs: a stopped service stays stopped, and the new
// servers go live with the next manual apply. Returns nil when skipped.
func (h *handlers) subsAutoApply(ctx context.Context) (*serversApplyResp, string) {
	if h.d.Service == nil {
		return nil, ""
	}
	if running, _ := h.d.Service.IsRunning(ctx); !running {
		return nil, ""
	}
	resp, _, err := h.applyServers(ctx, true)
	if err != nil {
		return &resp, err.Error()
	}
	if !resp.Applied {
		return &resp, resp.Error
	}
	return &resp, ""
}

// --- list sources ---

func (h *handlers) listsList(w http.ResponseWriter, r *http.Request) {
	srcs, err := h.d.Lists.List()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if srcs == nil {
		srcs = []*lists.Source{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": srcs})
}

type listsAddReq struct {
	URL      string `json:"url"`
	Type     string `json:"type"`
	Interval int    `json:"interval"`
}

func (h *handlers) listsAdd(w http.ResponseWriter, r *http.Request) {
	var req listsAddReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.URL == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("url is required"))
		return
	}
	src, err := h.d.Lists.Add(lists.Source{
		URL:      req.URL,
		Type:     req.Type,
		Interval: req.Interval,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	// Kick off an immediate fetch in the background.
	if h.d.ListRunner != nil {
		go h.d.ListRunner.FetchOne(src.ID)
	}
	writeJSON(w, http.StatusOK, src)
}

func (h *handlers) listsDelete(w http.ResponseWriter, r *http.Request) {
	if err := h.d.Lists.Delete(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) listsRefreshAll(w http.ResponseWriter, r *http.Request) {
	if h.d.ListRunner != nil {
		go h.d.ListRunner.FetchAll()
	}
	writeJSON(w, http.StatusOK, map[string]any{"refreshing": true})
}

func (h *handlers) listsRefreshOne(w http.ResponseWriter, r *http.Request) {
	if h.d.ListRunner != nil {
		go h.d.ListRunner.FetchOne(r.PathValue("id"))
	}
	writeJSON(w, http.StatusOK, map[string]any{"refreshing": true})
}

// --- helpers ---

type errorEnvelope struct {
	Error string `json:"error"`
	Data  any    `json:"data,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, errorEnvelope{Error: err.Error()})
}

// tailLines reads up to n trailing lines from path. Reads the whole file
// (logs on the router are small; we can optimize later).
// tailMaxBytes caps how much of the log file's tail tailLines reads into memory.
// The sing-box log at info level grows to hundreds of MB; the old io.ReadAll of
// the whole file blew the router's GOMEMLIMIT (120 MB) → OOM that killed the UI
// process and made /api/logs return nothing. 256 KiB is ~1–2k recent lines.
const tailMaxBytes = 256 << 10

func tailLines(path string, n int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var start int64
	if sz := fi.Size(); sz > tailMaxBytes {
		start = sz - tailMaxBytes
	}
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return nil, err
		}
	}
	body, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	// Seeking lands mid-line; drop the partial first line so we return whole ones.
	if start > 0 {
		for i := 0; i < len(body); i++ {
			if body[i] == '\n' {
				body = body[i+1:]
				break
			}
		}
	}
	lines := splitLines(string(body))
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, nil
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// --- update endpoints ---

// updateStatus returns the cached result of the last background version
// check plus the auto-update preferences — no network I/O.
func (h *handlers) updateStatus(w http.ResponseWriter, r *http.Request) {
	st := h.d.Update.Status()
	s, err := h.d.Settings.Get()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":              st,
		"auto_update_singbox": s.AutoUpdateSingBox,
		"auto_update_ui":      s.AutoUpdateUI,
		"update_check_hours":  s.UpdateCheckHours,
	})
}

// updateCheck forces a live check against GitHub and returns the fresh
// status.
func (h *handlers) updateCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.d.Update.Check(r.Context()))
}

// updateChangelog returns release notes for ?target=singbox|ui: the
// versions after the installed one, or the installed version's own notes.
func (h *handlers) updateChangelog(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("target")
	if target != "singbox" && target != "ui" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("unknown target %q (want singbox|ui)", target))
		return
	}
	cl, err := h.d.Update.Changelog(r.Context(), target)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, cl)
}

type updateApplyReq struct {
	Target string `json:"target"` // "singbox" | "ui"
}

// updateApply kicks off installing the latest release of the requested
// component and returns immediately: downloads can take minutes and must not
// die with the client connection, so the install runs detached and the UI
// tracks progress/outcome by polling /api/update/status (Updating +
// LastResult/LastError). For target "ui" the process self-restarts when the
// install succeeds.
func (h *handlers) updateApply(w http.ResponseWriter, r *http.Request) {
	var req updateApplyReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var err error
	switch req.Target {
	case "singbox":
		err = h.d.Update.UpdateSingBoxDetached()
	case "ui":
		err = h.d.Update.UpdateUIDetached()
	default:
		writeErr(w, http.StatusBadRequest, fmt.Errorf("unknown target %q (want singbox|ui)", req.Target))
		return
	}
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"target": req.Target, "started": true})
}
