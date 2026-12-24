package middleware

import (
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/ai/cache"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("WithCache", func() {
	cacheOf := func(config cache.Config) *cache.Cache {
		wrapped, err := Wrap(&scriptedProvider{}, WithCache(config))
		Expect(err).NotTo(HaveOccurred())
		caching, ok := wrapped.(*cachingProvider)
		Expect(ok).To(BeTrue(), "Wrap returned %T", wrapped)
		return caching.cache
	}

	It("reuses one open cache database for every provider built with the same config", func() {
		config := cache.Config{DBPath: filepath.Join(GinkgoT().TempDir(), "shared.db"), TTL: time.Hour}
		other := cache.Config{DBPath: filepath.Join(GinkgoT().TempDir(), "other.db"), TTL: time.Hour}

		first := cacheOf(config)

		Expect(cacheOf(config)).To(BeIdenticalTo(first))
		Expect(cacheOf(other)).NotTo(BeIdenticalTo(first))
	})
})
