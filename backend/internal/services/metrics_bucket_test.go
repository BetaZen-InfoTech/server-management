package services

import "testing"

func TestMetricsBucketSeconds(t *testing.T) {
	tests := []struct {
		period, interval string
		want             int64
	}{
		// Period ladder (no interval) — all stay well under the 900-bucket clamp.
		{"1h", "", 60},
		{"6h", "", 120},
		{"24h", "", 300},
		{"7d", "", 1800},
		{"30d", "", 7200},
		{"weird", "", 300},
		// Explicit interval overrides (that don't trip the clamp).
		{"24h", "5m", 300},
		{"24h", "2h", 7200},
		// Clamp: a window that would exceed ~900 buckets is widened. 24h/30s
		// would be 2880 buckets → clamped to 86400/900+1 = 97s.
		{"24h", "30s", 97},
		// Long ranges with the old hardcoded 5m would be 2016 / 8640 buckets —
		// now clamped under 1000 so the newest points are never dropped.
		{"7d", "5m", 673},   // 604800/900+1
		{"30d", "5m", 2881}, // 2592000/900+1
		{"30d", "60s", 2881},
		// Bad / unparseable intervals fall back to the period default.
		{"7d", "garbage", 1800},
		{"1h", "0m", 60},
		{"30d", "x", 7200},
	}
	for _, tc := range tests {
		if got := metricsBucketSeconds(tc.period, tc.interval); got != tc.want {
			t.Errorf("metricsBucketSeconds(%q,%q)=%d want %d", tc.period, tc.interval, got, tc.want)
		}
	}
}
