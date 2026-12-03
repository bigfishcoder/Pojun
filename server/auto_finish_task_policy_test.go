package server

import "testing"

func TestTaskRoundPolicy(t *testing.T) {
	zero, ten, hundred := 0, 10, 100
	cases := []struct {
		name     string
		enabled  bool
		override *int
		round    int64
		idle     int
		active   bool
		want     string
	}{
		{"inherit", true, nil, 80, 0, true, "auto_rounds"},
		{"unlimited", true, &zero, 100, 0, true, ""},
		{"lower-before", true, &ten, 9, 0, true, ""},
		{"lower-at", true, &ten, 10, 0, true, "auto_rounds"},
		{"higher-before", true, &hundred, 80, 0, true, ""},
		{"higher-at", true, &hundred, 100, 0, true, "auto_rounds"},
		{"disabled-inherit", false, nil, 100, 9, false, ""},
		{"disabled-explicit", false, &ten, 10, 0, true, "auto_rounds"},
		{"disabled-unlimited", false, &zero, 100, 9, false, ""},
		{"unlimited-preserves-idle", true, &zero, 10, 3, false, "auto_idle"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := autoFinishConfig{Enabled: tc.enabled, MaxRounds: 80, MinRounds: 5, IdleRounds: 3}
			reason, _, ok := evaluateAutoFinishForTask(tc.round, tc.idle, tc.active, 0, cfg, tc.override)
			if reason != tc.want || ok != (tc.want != "") {
				t.Fatalf("got (%q,%v), want %q", reason, ok, tc.want)
			}
			if cfg.MaxRounds != 80 {
				t.Fatal("mutated global configuration")
			}
		})
	}
}
