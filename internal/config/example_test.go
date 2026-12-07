package config

import "testing"

// The shipped example must load, validate and match the defaults apart from local.urls.
func TestExampleConfigMatchesDefaults(t *testing.T) {
	cfg, err := Load("../../config.example.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	want := valid()
	if got, exp := *cfg.Redacted(), *want.Redacted(); got.Cache != exp.Cache || got.Public != exp.Public || got.Log != exp.Log ||
		got.Local.Timeout != exp.Local.Timeout || got.Local.Cooldown != exp.Local.Cooldown || got.RequestDeadline != exp.RequestDeadline {
		t.Errorf("example differs from defaults:\n got %+v\nwant %+v", got, exp)
	}
}
