package services

import (
	"context"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// legacyMongoCacheGB is the WiredTiger cache size the MongoDB config page used
// to default to regardless of the box's RAM. On a 32 GB server hosting ~1.3 GB
// of tenant data it capped the shared mongod at 512 MB: one un-indexed poll
// re-read a whole collection every 2 s, evicting every OTHER app's pages
// (260 M page reads in 8 h) and making every app on the box slow.
const legacyMongoCacheGB = 0.5

// mongoCacheAutotuneKey marks that the one-time boot heal already ran, so an
// operator who later deliberately chooses a small cache is not overridden.
const mongoCacheAutotuneKey = "mongodb_cache_autotune"

// [ \t] rather than \s on purpose: \s also matches newlines, which would let a
// replace swallow an adjacent blank line.
var mongodCacheLineRe = regexp.MustCompile(`(?m)^([ \t]*cacheSizeGB:[ \t]*)([0-9]*\.?[0-9]+)[ \t]*\r?$`)

// recommendedMongoCacheGB sizes the WiredTiger cache for a SHARED hosting box:
// one eighth of RAM (mongod's own default of ~half the RAM would starve the
// hosted apps), rounded to 0.25 GB and clamped to [0.5, 8]. Unknown RAM (0)
// and tiny boxes keep the legacy 0.5 GB; under 2 GB of RAM it drops to
// WiredTiger's 0.25 GB floor.
func recommendedMongoCacheGB(memTotalBytes uint64) float64 {
	if memTotalBytes == 0 {
		return legacyMongoCacheGB
	}
	ramGB := float64(memTotalBytes) / (1 << 30)
	if ramGB < 1.75 {
		return 0.25
	}
	gb := math.Round(ramGB/8*4) / 4
	if gb < 0.5 {
		gb = 0.5
	}
	if gb > 8 {
		gb = 8
	}
	return gb
}

// parseMongodCacheGB extracts storage.wiredTiger.engineConfig.cacheSizeGB from
// raw mongod.conf text. ok is false when the line is absent (mongod then uses
// its own default) or commented out.
func parseMongodCacheGB(raw string) (gb float64, ok bool) {
	m := mongodCacheLineRe.FindStringSubmatch(raw)
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[2], 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

// replaceMongodCacheGB rewrites the cacheSizeGB line in raw mongod.conf text,
// leaving everything else byte-for-byte intact.
func replaceMongodCacheGB(raw string, gb float64) string {
	return mongodCacheLineRe.ReplaceAllString(raw, "${1}"+strconv.FormatFloat(gb, 'f', 2, 64))
}

// HealMongoCacheOnBoot lifts a mongod that is still pinned to the legacy
// 0.5 GB cache up to the RAM-based recommendation. It runs once per install
// (marker in server_config) and never restarts mongod: the new size is applied
// live through wiredTigerEngineRuntimeConfig and written to /etc/mongod.conf +
// the saved config so it survives the next restart / config save.
func (s *ConfigService) HealMongoCacheOnBoot(ctx context.Context) {
	col := s.db.Collection(database.ColServerConfig)
	if n, _ := col.CountDocuments(ctx, bson.M{"key": mongoCacheAutotuneKey}); n > 0 {
		return
	}
	raw, err := agent.ReadMongodConf(ctx)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	current, ok := parseMongodCacheGB(raw)
	if !ok {
		return // no explicit cap — mongod is on its own default
	}
	memTotal, _, _, _ := readMemInfo()
	want := recommendedMongoCacheGB(memTotal)
	if current > legacyMongoCacheGB || want <= current {
		return // operator-chosen value, or nothing to gain
	}

	if err := agent.SetMongoCacheSizeRuntime(ctx, want); err != nil {
		log.Warn().Err(err).Float64("cache_gb", want).Msg("mongo cache heal: runtime resize failed — leaving config untouched")
		return
	}
	if err := agent.WriteMongodConf(ctx, strings.TrimRight(replaceMongodCacheGB(raw, want), "\n")); err != nil {
		log.Warn().Err(err).Msg("mongo cache heal: resized live but could not persist to mongod.conf")
	}
	// Keep the saved templated config in step so the next "Save" on the MongoDB
	// config page doesn't write the old value back. No upsert: an absent doc
	// just means the page will read the on-disk value.
	_, _ = col.UpdateOne(ctx, bson.M{"key": "mongodb"}, bson.M{"$set": bson.M{"value.cachesizegb": want}})
	_, _ = col.UpdateOne(ctx,
		bson.M{"key": mongoCacheAutotuneKey},
		bson.M{"$set": bson.M{"key": mongoCacheAutotuneKey, "value": bson.M{"from_gb": current, "to_gb": want}, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
	log.Info().Float64("from_gb", current).Float64("to_gb", want).Msg("mongo cache heal: WiredTiger cache raised (no restart)")
}
