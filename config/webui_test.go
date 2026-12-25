package config

import "testing"

func TestWebUIValidation(t *testing.T) {
	if err := (WebUI{}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (WebUI{Enabled: true, Token: "short"}).Validate(); err == nil {
		t.Fatal("enabled WebUI accepted a short token")
	}
	web := WebUI{Enabled: true, Token: "0123456789abcdef"}
	if got := web.EffectiveListen(); got != "127.0.0.1:8080" {
		t.Fatalf("EffectiveListen() = %q", got)
	}
	if got := web.EffectiveDataDir(); got != "data" {
		t.Fatalf("EffectiveDataDir() = %q", got)
	}
}
