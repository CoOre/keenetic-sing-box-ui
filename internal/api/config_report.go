package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/CoOre/keenetic-sing-box-ui/internal/config"
	"github.com/CoOre/keenetic-sing-box-ui/internal/subs"
	"github.com/CoOre/keenetic-sing-box-ui/internal/system"
)

var numericVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// Only fixed descriptions, build metadata and counts belong in the shareable
// report. Even a command error or a subscription's last error can contain a URL.
func (h *handlers) configReport(w http.ResponseWriter, r *http.Request) {
	if !h.d.ConfigMu.TryLock() {
		writeErr(w, http.StatusConflict, errors.New("панель занята проверкой или изменением настроек, повторите позже"))
		return
	}
	defer h.d.ConfigMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	var out strings.Builder
	fmt.Fprintf(&out, "Панель %s · %s/%s\n", h.d.PanelBuild, runtime.GOOS, runtime.GOARCH)
	running, err := h.d.Service.IsRunning(ctx)
	switch {
	case err != nil:
		out.WriteString("Состояние службы определить не удалось\n")
	case running:
		out.WriteString("Служба sing-box работает\n")
	default:
		out.WriteString("Служба sing-box остановлена\n")
	}
	bin := h.d.Paths.SingBoxBin
	version, err := system.SingBoxVersion(ctx, h.d.Checker.Runner, bin)
	switch {
	case err == nil:
		out.WriteString("Команда sing-box version выполнена")
		if numericVersion.MatchString(version) {
			fmt.Fprintf(&out, " (%s)", version)
		}
		out.WriteByte('\n')
	case errors.Is(err, os.ErrNotExist):
		if _, statErr := os.Stat(bin); statErr == nil {
			out.WriteString("Бинарник sing-box найден, система не нашла загрузчик при запуске\n")
		} else {
			out.WriteString("Бинарник sing-box недоступен\n")
		}
	case errors.Is(err, os.ErrPermission):
		out.WriteString("Система отказала в запуске sing-box по правам доступа\n")
	default:
		out.WriteString("Не удалось выполнить sing-box version\n")
	}

	current, readErr := h.d.Config.Read()
	if readErr != nil {
		out.WriteString("Не удалось прочитать конфиг на диске\n")
	} else {
		res, _ := h.d.Checker.Check(ctx, h.d.Paths.SingBoxConfig)
		fmt.Fprintf(&out, "Проверка конфига на диске — %s\n", checkOutcome(res))
	}
	built, _, err := h.buildConfig(nil)
	if err != nil {
		out.WriteString("Не удалось собрать конфиг из сохранённых настроек\n")
	} else {
		fmt.Fprintf(&out, "Серверов в настройках — %d\n", built.servers)
		if readErr == nil {
			if bytes.Equal(current, built.body) {
				out.WriteString("Собранный конфиг совпадает с файлом на диске\n")
			} else {
				out.WriteString("Собранный конфиг отличается от файла на диске\n")
			}
		}
		res, warnings := h.validateConfig(ctx, built.body)
		fmt.Fprintf(&out, "Проверка перед применением — %s. Предупреждений — %d\n", checkOutcome(res), len(warnings)+len(built.warnings))
	}
	if h.d.Subs != nil {
		list, err := h.d.Subs.List()
		if err != nil {
			out.WriteString("Не удалось прочитать список подписок\n")
		} else {
			var failed, invalid int
			for _, s := range list {
				if s == nil {
					continue
				}
				if s.LastError != "" {
					failed++
				}
				if subs.ValidateHWID(s.HWID) != nil {
					invalid++
				}
			}
			fmt.Fprintf(&out, "Подписок — %d, с ошибкой последнего обновления — %d, с некорректным ручным HWID — %d\n", len(list), failed, invalid)
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		out.WriteString("Время диагностики истекло. Повторите проверку\n")
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"report": strings.TrimSpace(out.String())})
}

func checkOutcome(res config.CheckResult) string {
	if res.OK {
		return "прошла"
	}
	if res.FailureStage != "" {
		return "не прошла (" + res.FailureStage + ")"
	}
	return "не прошла"
}
