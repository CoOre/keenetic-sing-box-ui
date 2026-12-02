package api

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/CoOre/keenetic-sing-box-ui/internal/config"
)

func (h *handlers) urlTestGet(w http.ResponseWriter, r *http.Request) {
	s, err := h.d.Settings.Get()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, s.URLTest)
}

func (h *handlers) urlTestSave(w http.ResponseWriter, r *http.Request) {
	var opts config.URLTestOptions
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&opts); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := opts.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s, err := h.d.Settings.Get()
	if err == nil {
		s.URLTest = opts
		_, err = h.d.Settings.Save(s)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, opts)
}

// Clash delay probes update the same history used by the auto group. Read
// the successful startup snapshot so saving a draft cannot change those probes.
func (h *handlers) delayWithAppliedURL(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !q.Has("url") {
			probe, err := h.appliedProbeURL()
			if errors.Is(err, fs.ErrNotExist) {
				// A process started by an older init script has no snapshot.
				writeErr(w, http.StatusConflict, errors.New("адрес проверки неизвестен до следующего запуска sing-box"))
				return
			}
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			q.Set("url", probe)
			r.URL.RawQuery = q.Encode()
		}
		next.ServeHTTP(w, r)
	}
}

func (h *handlers) appliedProbeURL() (string, error) {
	body, err := os.ReadFile(filepath.Join(h.d.Paths.Opt, "var/run/sing-box-active.json"))
	if err != nil {
		return "", err
	}
	var cfg struct {
		Outbounds []struct{ Type, Tag, URL string }
	}
	if err := json.Unmarshal(body, &cfg); err != nil {
		return "", err
	}
	for _, out := range cfg.Outbounds {
		if out.Type == "urltest" && out.Tag == config.OutboundAutoTag && out.URL != "" {
			return out.URL, nil
		}
	}
	return config.DefaultURLTestProbe, nil
}
