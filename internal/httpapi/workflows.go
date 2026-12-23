package httpapi

import (
	"net/http"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/control"
	"github.com/kobe148/kea-agent/internal/orchestration"
)

func (a api) workflows(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	list, err := a.service.Workflows(r.Context(), p)
	if err != nil {
		return err
	}
	reply(w, 200, list)
	return nil
}

func (a api) submitWorkflow(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 {
		return agent.ErrInput
	}
	var spec orchestration.Spec
	if err := decode(w, r, &spec); err != nil {
		return err
	}
	flow, created, err := a.service.SubmitWorkflow(r.Context(), p, keys[0], spec)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	w.Header().Set("Location", "/v1/workflows/"+flow.ID)
	reply(w, status, flow)
	return nil
}

func (a api) workflow(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	flow, err := a.service.GetWorkflow(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	reply(w, 200, flow)
	return nil
}

func (a api) command(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	var body struct {
		Revision int64 `json:"revision"`
	}
	if err := decode(w, r, &body); err != nil {
		return err
	}
	flow, err := a.service.CommandWorkflow(r.Context(), p, r.PathValue("id"), r.PathValue("command"), body.Revision)
	if err != nil {
		return err
	}
	reply(w, 200, flow)
	return nil
}

func (a api) artifact(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	data, sum, err := a.service.Artifact(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="kea-workflow.json"`)
	w.Header().Set("ETag", `"`+sum+`"`)
	_, _ = w.Write(data)
	return nil
}

// Deliveries use an event ID or their original scheduled timestamp for
// idempotency. Only the caller can read the full graph at Location.
func (a api) deliver(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	var in control.Delivery
	if err := decode(w, r, &in); err != nil {
		return err
	}
	workflow, created, err := a.service.Deliver(r.Context(), p, r.PathValue("name"), in)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	w.Header().Set("Location", "/v1/workflows/"+workflow.ID)
	reply(w, status, struct {
		ID     string          `json:"id"`
		Status string          `json:"status"`
		Origin *control.Origin `json:"origin"`
	}{workflow.ID, workflow.Status, workflow.Origin})
	return nil
}
