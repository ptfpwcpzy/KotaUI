package app

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

func TestSelfSignedCertToggleRoundTrip(t *testing.T) {
	a := testApp(t)
	h, cookie := a.Handler(), login(t, a)
	w := request(t, h, http.MethodPost, "/api/inbounds", map[string]any{"name": "hy2", "type": "hysteria2", "port": 24443, "selfSignedCert": true}, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var created config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if !created.SelfSignedCert {
		t.Fatal("selfSignedCert not saved")
	}
	certPath := filepath.Join(a.runtime.DataDir, "certs", "selfsigned.crt")
	if _, err := os.Stat(certPath); err != nil {
		t.Fatalf("cert file: %v", err)
	}
	w = request(t, h, http.MethodGet, "/api/state", nil, cookie)
	var state struct {
		Inbounds []config.Inbound `json:"inbounds"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &state)
	if len(state.Inbounds) != 1 || !state.Inbounds[0].SelfSignedCert {
		t.Fatalf("echo: %#v", state.Inbounds)
	}
	w = request(t, h, http.MethodPatch, "/api/inbounds/"+created.ID, map[string]any{"name": "hy2", "type": "hysteria2", "port": 24443, "selfSignedCert": false}, cookie)
	if w.Code != http.StatusOK || a.store.Snapshot().Inbounds[0].SelfSignedCert {
		t.Fatalf("toggle off: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(certPath); err != nil {
		t.Fatalf("cert must be kept for reuse: %v", err)
	}
	w = request(t, h, http.MethodDelete, "/api/inbounds/"+created.ID, nil, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(certPath); err != nil {
		t.Fatalf("shared cert must survive inbound delete: %v", err)
	}
}
