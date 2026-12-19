package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeGlobal(t *testing.T, global string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("MOA_CONFIG_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(global), 0o600); err != nil {
		t.Fatal(err)
	}
}

func loadStale(t *testing.T, global string) StaleWorkConfig {
	t.Helper()
	writeGlobal(t, global)
	return LoadStaleWorkConfig()
}

func TestStaleWorkHoursFor(t *testing.T) {
	c := loadStale(t, `{"stale_work":{"hours":0,"owners":{"a":24,"b":0}}}`)
	if c.HoursFor("a") != 24 || c.HoursFor("b") != 0 || c.HoursFor("zzz") != 0 {
		t.Fatalf("%+v", c)
	}
	c = loadStale(t, `{"stale_work":{"hours":48,"owners":{"b":0}}}`)
	if c.HoursFor("x") != 48 || c.HoursFor("b") != 0 {
		t.Fatalf("%+v", c)
	}
	if loadStale(t, `{}`).HoursFor("x") != 0 {
		t.Fatal("absent block must be off")
	}
}

func TestStaleWorkInvalidIsSilentZero(t *testing.T) {
	for _, raw := range []string{
		`{"hours":-1}`, `{"hours":1.5}`, `{"hours":"3"}`, `{"hours":99999999999}`,
		`{"hours":24,"owners":{"a":-2}}`, `{"hours":24,"owners":{"":2}}`,
		`{"hours":24,"extra":1}`, `[]`, `7`,
		`{"hours":24,"window":{"from":"09:00","until":"09:00","tz":"Etc/UTC"}}`,
		`{"hours":24,"window":{"from":"9:00","until":"19:00","tz":"Etc/UTC"}}`,
		`{"hours":24,"window":{"from":"09:00","until":"19:00","tz":"Nowhere/City"}}`,
		`{"hours":24,"window":{"from":"09:00","until":"19:00"}}`,
	} {
		c := loadStale(t, `{"stale_work":`+raw+`}`)
		if c.HoursFor("a") != 0 || c.Hours != 0 || c.Window != nil {
			t.Errorf("%s → %+v", raw, c)
		}
	}
}

func TestStaleWorkInvalidDoesNotAffectOtherConfig(t *testing.T) {
	writeGlobal(t, `{"compact_at":1234,"stale_work":{"hours":"bad"}}`)
	if got := LoadGlobalConfig().CompactAt; got != 1234 {
		t.Fatalf("compact_at = %d", got)
	}
	if c := LoadStaleWorkConfig(); c.Hours != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestStaleWorkGlobalOnly(t *testing.T) {
	var project MoaConfig
	if err := json.Unmarshal([]byte(`{"stale_work":{"hours":1}}`), &project); err != nil {
		t.Fatal(err)
	}
	var global MoaConfig
	merged := mergeConfigs(global, project)
	if len(merged.StaleWork) != 0 {
		t.Fatalf("project enabled it: %s", merged.StaleWork)
	}
	if err := json.Unmarshal([]byte(`{"stale_work":{"hours":5}}`), &global); err != nil {
		t.Fatal(err)
	}
	if got := string(mergeConfigs(global, project).StaleWork); got != `{"hours":5}` {
		t.Fatalf("project overrode global: %s", got)
	}
}

func TestStaleWorkWindow(t *testing.T) {
	c := loadStale(t, `{"stale_work":{"hours":1,"window":{"from":"09:00","until":"19:00","tz":"Europe/Madrid"}}}`)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 19, h, m, 0, 0, time.UTC) }
	// Madrid is UTC+1 in December.
	for _, tc := range []struct {
		t    time.Time
		want bool
	}{{at(7, 59), false}, {at(8, 0), true}, {at(17, 59), true}, {at(18, 0), false}} {
		if got := c.Allows(tc.t); got != tc.want {
			t.Errorf("%s: %v", tc.t, got)
		}
	}
	c = loadStale(t, `{"stale_work":{"hours":1,"window":{"from":"22:00","until":"06:00","tz":"Etc/UTC"}}}`)
	if !c.Allows(at(23, 0)) || !c.Allows(at(5, 59)) || c.Allows(at(6, 0)) || c.Allows(at(12, 0)) {
		t.Fatal("overnight window")
	}
	if !loadStale(t, `{"stale_work":{"hours":1}}`).Allows(at(3, 0)) {
		t.Fatal("no window = always")
	}
}
