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
	certPath := filepath.Join(a.runtime.DataDir, "certs", "selfsigned", created.ID+".crt")
	if _, err := os.Stat(certPath); err != nil {
		t.Fatalf("cert file: %v", err)
	}
	w = request(t, h, http.MethodGet, "/api/inbounds", nil, cookie)
	var inbounds []config.Inbound
	_ = json.Unmarshal(w.Body.Bytes(), &inbounds)
	if len(inbounds) != 1 || !inbounds[0].SelfSignedCert {
		t.Fatalf("echo: %#v", inbounds)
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
	if _, err := os.Stat(certPath); !os.IsNotExist(err) {
		t.Fatalf("cert not cleaned: %v", err)
	}
}
