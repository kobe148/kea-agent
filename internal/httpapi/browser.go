package httpapi

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/control"
)

func (a api) pair(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	var in control.PairRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	link, err := a.service.PairTab(r.Context(), p, r.PathValue("id"), in)
	if err != nil {
		return err
	}
	reply(w, 201, link)
	return nil
}

var extensionOrigin = regexp.MustCompile(`^chrome-extension://[a-p]{32}$`)

// This endpoint deliberately has no general CORS policy. A Chrome extension
// uses an explicit loopback host permission. The origin check is defense in
// depth, never a substitute for the opaque, single-job capability.
func (a api) tab(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	auth, origin := r.Header.Values("Authorization"), r.Header.Values("Origin")
	if len(auth) != 1 || !strings.HasPrefix(auth[0], "KeaTab ") || len(origin) != 1 || !extensionOrigin.MatchString(origin[0]) {
		writeError(w, agent.ErrDenied)
		return
	}
	select {
	case a.requests <- struct{}{}:
		defer func() { <-a.requests }()
	default:
		writeError(w, agent.ErrLimit)
		return
	}
	var in control.TabRequest
	if err := decode(w, r, &in); err != nil {
		writeError(w, err)
		return
	}
	result, err := a.service.Tab(r.Context(), strings.TrimPrefix(auth[0], "KeaTab "), r.PathValue("op"), in)
	if errors.Is(err, agent.ErrEvidence) {
		err = agent.ErrInput
	}
	if err != nil {
		writeError(w, err)
		return
	}
	reply(w, 200, result)
}
