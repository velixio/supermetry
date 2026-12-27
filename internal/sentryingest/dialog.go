package sentryingest

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"supermetry/internal/dropstats"
	"supermetry/internal/sites"
)

// DialogPath is where the Sentry browser SDK loads its crash report dialog from.
const DialogPath = "/api/embed/error-page/"

//go:embed dialog.js
var dialogScript string

//go:embed dialog.json
var dialogMessages []byte

var dialogScripts = func() map[string]string {
	var languages map[string]json.RawMessage
	if err := json.Unmarshal(dialogMessages, &languages); err != nil {
		panic(err)
	}
	scripts := make(map[string]string, len(languages))
	for lang, messages := range languages {
		scripts[lang] = strings.Replace(dialogScript, "DIALOG_MESSAGES", string(messages), 1)
	}
	return scripts
}()

func dialogTarget(r *http.Request) (int32, EnvelopeHeader) {
	q := r.URL.Query()
	dsn := q.Get("dsn")
	u, err := url.Parse(dsn)
	if err != nil || len(q["dsn"]) != 1 || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return 0, EnvelopeHeader{}
	}
	if _, password := u.User.Password(); password || u.User.Username() == "" || u.RawQuery != "" || u.Fragment != "" {
		return 0, EnvelopeHeader{}
	}
	project := strings.TrimSuffix(u.Path, "/")
	project = project[strings.LastIndexByte(project, '/')+1:]
	id, err := strconv.ParseInt(project, 10, 32)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != project {
		return 0, EnvelopeHeader{}
	}
	return int32(id), EnvelopeHeader{DSN: dsn, EventID: normaliseEventID(q.Get("eventId"))}
}

func (h *Handler) serveDialogScript(w http.ResponseWriter, r *http.Request, site sites.Site, key sites.DSNKey, now time.Time) {
	if err := h.applyOrigin(w, r, key); err != nil {
		h.intake.Drop(site, now, dropstats.AppOriginRefused)
		h.fail(w, http.StatusForbidden, "origin not allowed")
		return
	}
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", corsAllowHeaders)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	lang, _, _ := strings.Cut(strings.ToLower(r.URL.Query().Get("lang")), "-")
	script, ok := dialogScripts[lang]
	if !ok {
		script = dialogScripts["en"]
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	io.WriteString(w, script)
}

func dialogReport(body []byte, eventID string) ([]byte, error) {
	form, err := url.ParseQuery(string(body))
	if err != nil || len(form["comments"]) != 1 {
		return nil, ErrInvalid
	}
	payload, err := json.Marshal(map[string]string{
		"event_id": eventID,
		"comments": form.Get("comments"),
		"email":    form.Get("email"),
	})
	if len(payload) > MaxFeedbackBytes {
		return nil, ErrTooLarge
	}
	return payload, err
}
