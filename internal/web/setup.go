package web

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/rodo-software/cinderline-runner/internal/manage"
	"github.com/rodo-software/cinderline-runner/internal/redact"
)

// setupTimeout bounds the closing request MakeSetupCode and CloseSetupCode
// send the app, best effort, as the CLI's.
const setupTimeout = 10 * time.Second

// setupWrites is held around making and closing a code, so two at once
// never both answer a code as the one stored. Not manage.Writes: the closing
// request may take setupTimeout, and config.json is not touched.
var setupWrites sync.Mutex

// setupRoutes adds making and closing the setup code to mux, what
// `setup-code 1|24` and `setup-code close` do, through the same functions
// (decision 2026-12-21-setup-window). The code is in the making request's
// answer only: the status the page reads never holds it.
func setupRoutes(mux *http.ServeMux, h *Handlers) {
	mux.HandleFunc("POST /api/setup-code", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			URL   string `json:"url"`
			Hours int    `json:"hours"`
		}
		if err := readBody(w, r, &b); err != nil {
			h.writeError(w, err)
			return
		}
		if h.refusedStopping(w) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), setupTimeout)
		defer cancel()
		setupWrites.Lock()
		sc, err := manage.MakeSetupCode(ctx, h.Secrets, h.Version, b.URL, b.Hours, time.Now())
		setupWrites.Unlock()
		if err != nil {
			h.writeError(w, err)
			return
		}
		h.setupChanged()
		h.Log.Info("setup code made on the web page", "url", sc.URL, "until", sc.ExpiresAt)
		writeJSON(w, sc)
	})
	// told is false when the app could not be told: it shows the window until
	// its end or until an admin closes it there, and nothing comes through.
	mux.HandleFunc("DELETE /api/setup-code", func(w http.ResponseWriter, r *http.Request) {
		if h.refusedStopping(w) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), setupTimeout)
		defer cancel()
		setupWrites.Lock()
		sc, notTold, err := manage.CloseSetupCode(ctx, h.Secrets, h.Version, time.Now())
		setupWrites.Unlock()
		if err != nil {
			h.writeError(w, err)
			return
		}
		h.setupChanged()
		if sc.Code != "" {
			h.Log.Info("setup window closed on the web page", "url", sc.URL)
		}
		if notTold != nil {
			h.Log.Warn("Cinderline could not be told the setup window closed", "url", sc.URL, "err", redact.String(notTold.Error()))
		}
		writeJSON(w, map[string]bool{"closed": sc.Code != "", "told": notTold == nil})
	})
}

func (h *Handlers) setupChanged() {
	if h.SetupChanged != nil {
		h.SetupChanged()
	}
}
