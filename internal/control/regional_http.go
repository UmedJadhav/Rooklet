package control

import "net/http"

func (h *HTTP) residency(w http.ResponseWriter, r *http.Request) {
	var in Residency
	if err := decode(w, r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, nil, h.service.ConfigureResidency(r.Context(), h.requestScope(r), r.PathValue("id"), in, r.Header.Get("Idempotency-Key")))
}
func (h *HTTP) prepareRegion(w http.ResponseWriter, r *http.Request) {
	reply(w, nil, h.service.PrepareRegion(r.Context(), h.requestScope(r), r.PathValue("id"), r.PathValue("region")))
}
func (h *HTTP) regionalStatus(w http.ResponseWriter, r *http.Request) {
	out, err := h.service.Store.RegionalStatus(r.Context(), h.requestScope(r), r.PathValue("id"))
	reply(w, out, err)
}
func (h *HTTP) shiftRegion(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Release  string
		Percent  int
		Expected int64
		Rollback bool
	}
	if err := decode(w, r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	out, err := h.service.Store.ShiftRegion(r.Context(), h.requestScope(r), r.PathValue("id"), in.Release, in.Percent, in.Expected, in.Rollback, r.Header.Get("Idempotency-Key"))
	reply(w, out, err)
}
