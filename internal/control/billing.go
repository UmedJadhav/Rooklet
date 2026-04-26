package control

import (
	"encoding/json"
	"net/http"
	"rooklet.local/rooklet/internal/billing"
)

func (h *HTTP) invoice(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if h.billing == nil || !p.TenantAdmin {
		reply(w, nil, ErrNotFound)
		return
	}
	out, e := h.billing.Invoice(r.Context(), p.Scope.Tenant)
	reply(w, out, e)
}
func (h *HTTP) payment(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if h.billing == nil || !p.Allows("admin") {
		reply(w, nil, ErrNotFound)
		return
	}
	if r.URL.Path == "/v1/billing/checkout" {
		var in struct{}
		if e := decode(w, r, &in); e != nil {
			reply(w, nil, e)
			return
		}
		id, e := h.billing.Checkout(r.Context(), p.Scope.Tenant, r.Header.Get("Idempotency-Key"))
		reply(w, map[string]any{"ID": id, "Simulated": true, "Message": "No payment collected. Use mock-event to simulate payment lifecycle."}, e)
		return
	}
	var event billing.Event
	if e := decode(w, r, &event); e != nil {
		reply(w, nil, e)
		return
	}
	if event.Tenant != "" && event.Tenant != p.Scope.Tenant {
		reply(w, nil, ErrNotFound)
		return
	}
	event.Tenant = p.Scope.Tenant
	// Signing simulator and webhook require a live owner credential in this PoC.
	// This is intentionally not a publicly trusted real-provider webhook.
	b, _ := json.Marshal(event)
	signature := r.Header.Get("X-Mock-Signature")
	if r.URL.Path == "/v1/billing/mock-event" {
		signature = h.billing.Sign(b)
	}
	e := h.billing.Apply(r.Context(), b, signature)
	if e == billing.ErrInvalid {
		e = ErrInvalid
	}
	reply(w, map[string]bool{"Simulated": true}, e)
}
