package services

import (
	"strings"
	"testing"
)

func TestRecommendedMongoCacheGB(t *testing.T) {
	const gib = uint64(1) << 30
	cases := []struct {
		name string
		mem  uint64
		want float64
	}{
		{"unknown RAM keeps legacy", 0, 0.5},
		{"1 GB box drops to the WiredTiger floor", 1 * gib, 0.25},
		{"2 GB box", 2 * gib, 0.5},
		{"4 GB box", 4 * gib, 0.5},
		{"8 GB box", 8 * gib, 1},
		{"16 GB box", 16 * gib, 2},
		// A "32 GB" VPS reports ~31.3 GiB MemTotal — must still round to 4.
		{"32 GB box (31.3 GiB reported)", 32094 * (1 << 20), 4},
		{"64 GB box", 64 * gib, 8},
		{"256 GB box is capped", 256 * gib, 8},
	}
	for _, c := range cases {
		if got := recommendedMongoCacheGB(c.mem); got != c.want {
			t.Errorf("%s: recommendedMongoCacheGB(%d) = %v, want %v", c.name, c.mem, got, c.want)
		}
	}
}

const sampleMongodConf = `storage:
  dbPath: /var/lib/mongodb
  engine: wiredTiger
  wiredTiger:
    engineConfig:
      cacheSizeGB: 0.50
systemLog:
  destination: file
net:
  port: 27017
  bindIp: 0.0.0.0
security:
  authorization: enabled
`

func TestParseMongodCacheGB(t *testing.T) {
	if gb, ok := parseMongodCacheGB(sampleMongodConf); !ok || gb != 0.5 {
		t.Fatalf("parse sample = %v, %v; want 0.5, true", gb, ok)
	}
	if _, ok := parseMongodCacheGB("storage:\n  dbPath: /var/lib/mongodb\n"); ok {
		t.Error("absent cacheSizeGB must report ok=false")
	}
	if _, ok := parseMongodCacheGB("    #  cacheSizeGB: 2\n"); ok {
		t.Error("commented-out cacheSizeGB must report ok=false")
	}
	if gb, ok := parseMongodCacheGB("      cacheSizeGB: 4\r\n"); !ok || gb != 4 {
		t.Errorf("integer value with CRLF = %v, %v; want 4, true", gb, ok)
	}
}

func TestReplaceMongodCacheGB(t *testing.T) {
	out := replaceMongodCacheGB(sampleMongodConf, 4)
	if gb, ok := parseMongodCacheGB(out); !ok || gb != 4 {
		t.Fatalf("after replace parse = %v, %v; want 4, true", gb, ok)
	}
	// Only the one line may change.
	if strings.Replace(sampleMongodConf, "cacheSizeGB: 0.50", "cacheSizeGB: 4.00", 1) != out {
		t.Errorf("replace touched more than the cacheSizeGB line:\n%s", out)
	}
	// No cacheSizeGB line → text is returned untouched.
	plain := "net:\n  port: 27017\n"
	if replaceMongodCacheGB(plain, 4) != plain {
		t.Error("conf without cacheSizeGB must be left untouched")
	}
}
