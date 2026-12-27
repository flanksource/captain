package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("captain ai mock over HTTPS", func() {
	var (
		opts    AIMockOptions
		trusted *http.Client
	)

	BeforeEach(func() {
		dir := GinkgoT().TempDir()
		opts = AIMockOptions{
			Scenario: mockScenario, Addr: freeLoopbackAddr(), OpenAddr: freeLoopbackAddr(),
			TLSCert: filepath.Join(dir, "cert.pem"), TLSKey: filepath.Join(dir, "key.pem"),
		}
		roots := x509.NewCertPool()
		roots.AddCert(writeLoopbackCertificate(opts.TLSCert, opts.TLSKey))
		transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
		DeferCleanup(transport.CloseIdleConnections)
		trusted = &http.Client{Transport: transport, Timeout: 5 * time.Second}
	})

	It("serves both protocols with the certificate it is given", func() {
		ctx, cancel := context.WithCancel(context.Background())
		finished := make(chan AIMockResult, 1)
		go func() {
			defer GinkgoRecover()
			result, err := RunAIMock(ctx, opts)
			Expect(err).NotTo(HaveOccurred())
			finished <- result.(AIMockResult)
		}()

		for _, addr := range []string{opts.Addr, opts.OpenAddr} {
			Eventually(func() (int, error) { return getStatus(trusted, "https://"+addr+"/v1/models") }, "5s").Should(Equal(http.StatusOK))
			_, err := getStatus(http.DefaultClient, "https://"+addr+"/v1/models")
			Expect(err).To(MatchError(ContainSubstring("certificate")), "a client that does not trust the certificate is not served")
			Expect(getStatus(http.DefaultClient, "http://"+addr+"/v1/models")).To(Equal(http.StatusBadRequest), "there is no plain HTTP beside it")
		}

		response, err := trusted.Post("https://"+opts.Addr+"/v1/messages", "application/json",
			strings.NewReader(`{"model":"claude-test","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"What is the capital of France?"}]}`))
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = response.Body.Close() }()
		Expect(io.ReadAll(response.Body)).To(ContainSubstring("event: message_stop"))

		cancel()
		var result AIMockResult
		Eventually(finished, "5s").Should(Receive(&result))
		Expect(result.Anthropic).To(Equal("https://" + opts.Addr))
		Expect(result.OpenAI).To(Equal("https://" + opts.OpenAddr + "/v1"))
		Expect(result.Env).To(ContainElements("ANTHROPIC_BASE_URL="+result.Anthropic, "OPENAI_BASE_URL="+result.OpenAI))
	})

	It("exports https URLs", func() {
		Expect(mockEnv(opts, "")).To(ContainElements(
			"ANTHROPIC_BASE_URL=https://"+opts.Addr, "OPENAI_BASE_URL=https://"+opts.OpenAddr+"/v1"))
	})

	DescribeTable("refuses half a certificate, with --env too", func(ctx SpecContext, change func(*AIMockOptions)) {
		change(&opts)
		_, err := RunAIMock(ctx, opts)
		Expect(err).To(MatchError("--tls-cert and --tls-key must be given together"))
	},
		Entry("no key", func(o *AIMockOptions) { o.TLSKey = "" }, SpecTimeout(5*time.Second)),
		Entry("no certificate", func(o *AIMockOptions) { o.TLSCert = "" }, SpecTimeout(5*time.Second)),
		Entry("no key, with --env", func(o *AIMockOptions) { o.TLSKey, o.Env = "", true }, SpecTimeout(5*time.Second)),
	)

	It("names the files of a certificate that it cannot load", SpecTimeout(5*time.Second), func(ctx SpecContext) {
		Expect(os.WriteFile(opts.TLSCert, []byte("not a certificate"), 0o600)).To(Succeed())
		_, err := RunAIMock(ctx, opts)
		Expect(err).To(MatchError(And(ContainSubstring(opts.TLSCert), ContainSubstring(opts.TLSKey))))
	})
})

func getStatus(client *http.Client, url string) (int, error) {
	response, err := client.Get(url)
	if err != nil {
		return 0, err
	}
	return response.StatusCode, response.Body.Close()
}

func freeLoopbackAddr() string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	defer func() { _ = listener.Close() }()
	return listener.Addr().String()
}

// writeLoopbackCertificate writes a self-signed certificate for 127.0.0.1.
func writeLoopbackCertificate(certFile, keyFile string) *x509.Certificate {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Expect(err).NotTo(HaveOccurred())
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "captain ai mock"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	Expect(err).NotTo(HaveOccurred())
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	Expect(err).NotTo(HaveOccurred())
	Expect(os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)).To(Succeed())
	Expect(os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600)).To(Succeed())
	certificate, err := x509.ParseCertificate(der)
	Expect(err).NotTo(HaveOccurred())
	return certificate
}
