package ai

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/captain/internal/snapshots"
	"github.com/flanksource/clicky/cache/swr"
)

// adapterCacheTTL bounds how long a probed adapter set is reused. A long-running
// server (whoami-backed model menu, prompt schema) refreshes on this cadence so
// key/login/model changes surface without a probe per request.
const adapterCacheTTL = 60 * time.Second

// ErrAdapterProbeUnsettled reports that authentication state changed throughout
// adapter discovery. The returned adapter snapshot remains usable but is not
// cached.
var ErrAdapterProbeUnsettled = errors.New("adapter probe did not settle")

// adapterAuthProbe captures the current host identity before a cache lookup;
// adapterProbe resolves adapters from that same frozen snapshot. Both are
// package vars so tests can substitute deterministic, network-free stubs.
var adapterAuthProbe = OSAuthProbe
var adapterProbe = func(probe AuthProbe) ([]AdapterStatus, error) {
	return ProbeAdapters(WhoamiOptions{Models: true}, probe)
}

var adapterCache = snapshots.Pool

type changedProbe struct {
	latest  []AdapterStatus
	current AuthProbe
}

func (e *changedProbe) Error() string { return ErrAdapterProbeUnsettled.Error() }

// ProviderCatalog validates host identity before serving any snapshot.
func ProviderCatalog(opts WhoamiOptions, now time.Time) ([]AdapterStatus, error) {
	auth, probe := adapterAuthProbe, adapterProbe
	if opts.Mode != "" || opts.Provider != "" || !opts.Models || opts.NoCache {
		probe = func(raw AuthProbe) ([]AdapterStatus, error) { return ProbeAdapters(opts, raw) }
	}
	policy := snapshots.Providers
	policy.Now = func() time.Time { return now }
	policy.Force = opts.NoCache
	var changed *changedProbe
	raw := auth()
	for range 2 {
		if raw.ProbeError != nil {
			return nil, raw.ProbeError
		}
		hint := freezeAuthProbeHint(raw)
		key := fmt.Sprintf("%q/%q/%t/%s", opts.Mode, opts.Provider, opts.Models, hint.stateFingerprint)
		result, err := swr.LoadLocal(context.Background(), adapterCache, policy, key, func(context.Context) ([]AdapterStatus, error) {
			frozen := freezeAuthProbe(raw)
			adapters, err := probe(frozen)
			if err != nil {
				return nil, err
			}
			current := auth()
			if current.ProbeError != nil {
				return nil, current.ProbeError
			}
			if freezeAuthProbe(current).stateFingerprint != frozen.stateFingerprint || freezeAuthProbeHint(current).stateFingerprint != hint.stateFingerprint {
				return nil, &changedProbe{latest: adapters, current: current}
			}
			return adapters, nil
		})
		if errors.As(err, &changed) {
			raw = changed.current
			continue
		}
		if err != nil {
			return nil, err
		}
		return ApplyDisabled(result), nil
	}
	return ApplyDisabled(changed.latest), ErrAdapterProbeUnsettled
}

// freezeAuthProbeHint captures the same state dimensions as freezeAuthProbe but
// uses file metadata in place of file contents when the host probe supports it.
func freezeAuthProbeHint(probe AuthProbe) AuthProbe {
	if probe.FileMetadataIdentity != nil {
		probe.FileIdentity = probe.FileMetadataIdentity
	}
	return freezeAuthProbe(probe)
}
