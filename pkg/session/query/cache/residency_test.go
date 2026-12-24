package cache

import (
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/database"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestResidency(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Session residency")
}

var _ = Describe("L0 residency", func() {
	It("ranks a detail touch ahead of idle and completed rows", func() {
		now := time.Now()
		row := database.SessionCacheRow{Activity: now.Add(-8 * time.Hour)}
		row.LifecycleStatus = "running"
		idle := rowReference(row)
		Expect(idle).To(BeTemporally("<", now))
		Expect(idle).To(BeTemporally(">", now.Add(-time.Hour)))
		row.LifecycleStatus = "completed"
		Expect(rowReference(row)).To(BeTemporally("<", now.Add(-time.Hour)))
		row.LifecycleStatus = "failed"
		Expect(rowReference(row)).To(BeTemporally(">", now.Add(-time.Hour)))
		row.Live = true
		Expect(rowReference(row)).To(BeTemporally(">", idle))
	})
})
