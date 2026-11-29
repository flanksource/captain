package hook

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSessionHook(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Session Hook")
}
