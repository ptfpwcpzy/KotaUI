package config

import (
	"encoding/json"
	"testing"
)

func TestOldDashboardSettingsFieldsIgnored(t *testing.T) {
	var s State
	err := json.Unmarshal([]byte(`{"settings":{"domain":"x","monthlyQuotaGB":1000,"bandwidthMbps":500,"trafficDirection":"both"}}`), &s)
	if err != nil {
		t.Fatal(err)
	}
	if s.Settings.Domain != "x" {
		t.Fatalf("domain lost: %+v", s.Settings)
	}
}
