package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/CoOre/keenetic-sing-box-ui/internal/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A credential generation owns its plans. Rotation waits for in-flight calls
// before revoking both the credential and its previews.
type routeMCP struct {
	*handlers
	credentials sync.RWMutex
	plans       map[string]*routePlan // protected by ConfigMu
}

func (h *handlers) registerMCP(mux *http.ServeMux, a *auth.Authenticator) {
	m := &routeMCP{handlers: h, plans: make(map[string]*routePlan)}
	server := mcp.NewServer(&mcp.Implementation{Name: "keenetic-sing-box-ui", Version: "1"}, nil)
	read := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(server, &mcp.Tool{Name: "trace_route", Description: "Explain routing for a domain or IP. REDIRECT covers TCP only.", Annotations: read}, m.trace)
	mcp.AddTool(server, &mcp.Tool{Name: "plan_domain_route", Description: "Preview adding an exact hostname to route_domains. Show the change and restart requirement before requesting approval.", Annotations: read}, m.preview)
	mcp.AddTool(server, &mcp.Tool{Name: "plan_network_routes", Description: "Preview one batch of IPv4 route_cidr and exclude_cidr additions/removals. Report duplicates and overlapping rules. Show all changes before calling apply_domain_route with its plan_id.", Annotations: read}, m.previewNetworks)
	mcp.AddTool(server, &mcp.Tool{Name: "apply_domain_route", Description: "Apply the reviewed domain or network plan and restart sing-box. Request user approval before invoking.", Annotations: &mcp.ToolAnnotations{IdempotentHint: true}}, m.apply)
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 32 << 10, CrossOriginProtection: http.NewCrossOriginProtection()})
	mux.Handle("/mcp", m.authorize(transport))
	for _, method := range []string{"GET", "POST", "DELETE"} {
		mux.Handle(method+" /api/mcp/access", a.RequireAuth(a.RequireCSRF(http.HandlerFunc(m.access))))
	}
}

func (m *routeMCP) tokenPath() string {
	return filepath.Join(filepath.Dir(m.d.Settings.Path), "mcp-token.sha256")
}

func (m *routeMCP) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origins := r.Header.Values("Origin")
		if r.TLS == nil || (len(origins) > 0 && (len(origins) != 1 || origins[0] != "https://"+r.Host)) {
			http.Error(w, "HTTPS and a trusted origin are required", http.StatusForbidden)
			return
		}
		m.credentials.RLock()
		defer m.credentials.RUnlock()
		digest, err := os.ReadFile(m.tokenPath())
		if err != nil {
			http.NotFound(w, r)
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		actual := sha256.Sum256([]byte(token))
		if !ok || subtle.ConstantTimeCompare(digest, actual[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "invalid MCP token", http.StatusUnauthorized)
			return
		}
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(15 * time.Second))
		next.ServeHTTP(w, r)
	})
}

func (m *routeMCP) access(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	m.credentials.Lock()
	defer m.credentials.Unlock()
	path := m.tokenPath()
	switch r.Method {
	case http.MethodGet:
		_, err := os.Stat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			writeErr(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"enabled": err == nil})
	case http.MethodPost:
		if r.TLS == nil {
			http.Error(w, "Откройте панель по HTTPS для выпуска токена", http.StatusForbidden)
			return
		}
		token := randomID()
		digest := sha256.Sum256([]byte(token))
		if err := writePrivateFile(path, digest[:]); err != nil {
			writeErr(w, 500, err)
			return
		}
		m.d.ConfigMu.Lock()
		clear(m.plans)
		m.d.ConfigMu.Unlock()
		writeJSON(w, 200, map[string]string{"token": token})
	case http.MethodDelete:
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			writeErr(w, 500, err)
			return
		}
		m.d.ConfigMu.Lock()
		clear(m.plans)
		m.d.ConfigMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
}

func randomID() string {
	var buf [32]byte
	_, _ = rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

func writePrivateFile(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, body, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

type traceInput struct {
	Target string `json:"target"`
}
type domainInput struct {
	Domain string `json:"domain"`
}
type applyInput struct {
	PlanID string `json:"plan_id"`
}

func (m *routeMCP) trace(ctx context.Context, _ *mcp.CallToolRequest, in traceInput) (*mcp.CallToolResult, routeReport, error) {
	report, err := m.report(ctx, in.Target)
	return nil, report, err
}
