// Package snapshots defines process-wide budgets and freshness policies for Captain.
package snapshots

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/flanksource/clicky/cache/swr"
	"github.com/flanksource/commons/logger"
)

const MiB = 1 << 20
const day = 24 * time.Hour

var Target = memoryTarget()
var Pool = swr.NewLocalPool(Target * 3 / 5)

func memoryTarget() int64 {
	raw, ok := os.LookupEnv("CAPTAIN_CACHE_MEMORY_MIB")
	if !ok {
		return 128 * MiB
	}
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || n < 1 {
		panic(fmt.Sprintf("CAPTAIN_CACHE_MEMORY_MIB must be a positive integer, got %q", raw))
	}
	return n * MiB
}

func options(name string, limit int64, fresh, maxFresh, stale, maxStale time.Duration) swr.LocalOptions {
	policy := swr.Policy{FreshFor: fresh, MaxFreshFor: maxFresh, StaleFor: stale, MaxLocalAge: maxFresh + maxStale, MaxSharedAge: maxFresh + maxStale}
	for i, quiet := range []time.Duration{5 * time.Minute, time.Hour, day, 7 * day} {
		factor := []int{2, 5, 15, 60}[i]
		policy.Bands = append(policy.Bands, swr.Band{QuietFor: quiet, Multiplier: factor, StaleFor: min(maxStale, stale*time.Duration(factor))})
	}
	return swr.LocalOptions{Group: name, Limit: limit, Policy: policy, OnError: func(err error) { logger.Warnf("refresh %s: %v", name, err) }}
}

var (
	Prompts    = options("prompts", 8*MiB, 5*time.Minute, day, 7*day, 30*day)
	Providers  = options("providers", 4*MiB, time.Minute, time.Hour, day, 7*day)
	Pages      = options("queries", 4*MiB, 15*time.Second, 10*time.Minute, 5*time.Minute, day)
	Live       = options("queries", 4*MiB, 2*time.Second, 30*time.Second, 30*time.Second, 5*time.Minute)
	Transcript = options("transcripts", 0, time.Second, 5*time.Second, 10*time.Second, 30*time.Second)
	Terminal   = options("transcripts", 0, time.Hour, 7*day, 7*day, 30*day)
)
