package httpapi

import (
	"github.com/kobe148/kea-agent/internal/control"
	"net/http"
)

func (a api) session(w http.ResponseWriter, _ *http.Request, p control.Principal) error {
	session, err := a.service.Session(p)
	if err != nil {
		return err
	}
	reply(w, 200, session)
	return nil
}

func (a api) runs(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	list, err := a.service.Runs(r.Context(), p)
	if err != nil {
		return err
	}
	reply(w, 200, list)
	return nil
}

func (a api) offers(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	offers, err := a.service.Offers(r.Context(), p)
	if err != nil {
		return err
	}
	reply(w, 200, offers)
	return nil
}
