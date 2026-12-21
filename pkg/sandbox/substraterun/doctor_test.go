package substraterun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"
)

var _ = Describe("substrate doctor diagnostics", func() {
	It("attributes malformed references and paths to their settings without exposing secrets", func() {
		o, err := decode(map[string]any{
			"envAPI": "env.example.com:443", "control": "control.example.com:443", "template": "runner",
			"trustBundle": "relative.pem", "credentials": []any{
				map[string]any{"provider": "openai", "auth": "api-key", "uri": "private-value"},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		var failures []string
		checkModelAccess(o, func(label, detail string, err error) {
			Expect(detail).NotTo(ContainSubstring("private-value"))
			if err != nil {
				Expect(err.Error()).NotTo(ContainSubstring("private-value"))
				failures = append(failures, label)
			}
		})
		Expect(failures).To(ConsistOf("Model credentials", "Trust bundle"))
	})

	It("reports expired tokens and missing certificates without exposing the bearer token", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, "token")
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour)),
		}).SignedString([]byte(GinkgoT().Name()))
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(path, []byte(token), 0600)).To(Succeed())
		defaults := captainconfig.SandboxDefaults{Backends: map[string]captainconfig.SandboxBackend{
			"demo": {Kind: "substrate", Options: map[string]any{
				"envAPI": "env.example.com:443", "control": "control.example.com:443", "template": "runner",
				"clientCert": filepath.Join(dir, "missing.crt"), "clientKey": filepath.Join(dir, "missing.key"), "tokenFile": path,
			}},
		}}
		checks, err := Doctor(ctx, defaults, DoctorOptions{Backend: "demo"})
		Expect(err).To(MatchError(ContainSubstring("captain substrate configure")))
		Expect(checks).To(ContainElements(
			MatchFields(IgnoreExtras, Fields{"Check": Equal("Client certificate"), "Status": Equal("failed"), "Detail": ContainSubstring("missing.crt")}),
			MatchFields(IgnoreExtras, Fields{"Check": Equal("Control token"), "Status": Equal("failed"), "Detail": ContainSubstring("token expired")}),
		))
		data, err := json.Marshal(checks)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring(token))
	})

	DescribeTable("rejects invalid selections", func(ctx SpecContext, name, message string) {
		defaults := captainconfig.SandboxDefaults{Backends: map[string]captainconfig.SandboxBackend{"local": {Kind: "docker"}}}
		_, err := Doctor(ctx, defaults, DoctorOptions{Backend: name})
		Expect(err).To(MatchError(ContainSubstring(message)))
	}, Entry("no configured substrate", "", "no substrate backends"),
		Entry("unknown backend", "missing", "unknown backend"),
		Entry("another kind", "local", "expected substrate"))
})
