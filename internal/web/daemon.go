package web

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/rodo-software/cinderline-runner/internal/manage"
)

var errUpdateRuns = errors.New("an update runs already")

// daemonRoutes adds the daemon's actions to mux: stop, drain, update and
// rotating the CA, each a POST without a body (CLR-303).
func daemonRoutes(mux *http.ServeMux, h *Handlers) {
	mux.HandleFunc("POST /api/daemon/stop", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		http.NewResponseController(w).Flush() // answer before the server closes
		h.Stop()
	})
	mux.HandleFunc("POST /api/daemon/drain", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		http.NewResponseController(w).Flush()
		h.Drain()
	})
	// No reload: each container takes the CA as it is when it starts.
	mux.HandleFunc("POST /api/daemon/rotate-ca", func(w http.ResponseWriter, r *http.Request) {
		if h.refusedStopping(w) {
			return
		}
		a, err := manage.RotateCA(h.Paths)
		if err != nil {
			h.writeError(w, err)
			return
		}
		h.Log.Info("runner CA rotated", "certificate", a.CertFile, "expires", a.Cert.NotAfter)
		w.WriteHeader(http.StatusNoContent)
	})
	// The same script from the same place as `update`; nothing of the request is used.
	mux.HandleFunc("POST /api/daemon/update", func(w http.ResponseWriter, r *http.Request) {
		if !h.Update() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{"error": translate(h.language(nil), errUpdateRuns.Error())})
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
}
