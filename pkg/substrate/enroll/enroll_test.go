// Specs for enrolling a machine with a substrate's cluster: a client certificate issued for a key
// that never leaves the machine, the service account it acts as, and the permissions it all needs.
package enroll_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/substrate/enroll"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	authenticationv1 "k8s.io/api/authentication/v1"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// issuingCluster is a cluster whose cert-manager answers every CertificateRequest the way issue
// says, and records what it was sent.
func issuingCluster(issue func(request *unstructured.Unstructured)) (*dynamicfake.FakeDynamicClient, *[]*unstructured.Unstructured) {
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{enroll.CertificateRequests: "CertificateRequestList"})
	sent := &[]*unstructured.Unstructured{}
	client.PrependReactor("create", "certificaterequests", func(action k8stesting.Action) (bool, runtime.Object, error) {
		request := action.(k8stesting.CreateAction).GetObject().(*unstructured.Unstructured)
		*sent = append(*sent, request.DeepCopy())
		issue(request)
		return false, nil, nil
	})
	return client, sent
}

// signedBy issues every request with ca, as cert-manager's CA issuer does.
func signedBy(t *testing.T, ca *testCA) func(*unstructured.Unstructured) {
	return func(request *unstructured.Unstructured) {
		encoded, _, _ := unstructured.NestedString(request.Object, "spec", "request")
		csrPEM, err := base64.StdEncoding.DecodeString(encoded)
		require.NoError(t, err)
		block, _ := pem.Decode(csrPEM)
		csr, err := x509.ParseCertificateRequest(block.Bytes)
		require.NoError(t, err)
		require.NoError(t, csr.CheckSignature())
		certPEM := ca.sign(t, csr)
		require.NoError(t, unstructured.SetNestedField(request.Object, base64.StdEncoding.EncodeToString(certPEM), "status", "certificate"))
	}
}

func TestIssueCertificateGetsACertificateForAKeyThatStaysHere(t *testing.T) {
	ca := newTestCA(t)
	cluster, sent := issuingCluster(signedBy(t, ca))

	certificate, err := enroll.IssueCertificate(testContext(t), cluster, enroll.CertificateOptions{
		Namespace: "gavel", Issuer: "substrate-clients", Name: "captain-alice-1", CommonName: "alice@laptop", Lifetime: 2160 * time.Hour,
	})
	require.NoError(t, err)

	pair, err := tls.X509KeyPair(certificate.Cert, certificate.Key)
	require.NoError(t, err, "the certificate is for the key it came with")
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	require.NoError(t, err)
	assert.Equal(t, "alice@laptop", leaf.Subject.CommonName)
	assert.Equal(t, leaf.NotAfter, certificate.NotAfter)

	require.Len(t, *sent, 1)
	request := (*sent)[0]
	assert.Equal(t, "captain-alice-1", request.GetName())
	assert.Equal(t, "gavel", request.GetNamespace())
	issuer, _, _ := unstructured.NestedStringMap(request.Object, "spec", "issuerRef")
	assert.Equal(t, map[string]string{"name": "substrate-clients", "kind": "Issuer", "group": "cert-manager.io"}, issuer)
	usages, _, _ := unstructured.NestedStringSlice(request.Object, "spec", "usages")
	assert.Equal(t, []string{"client auth"}, usages)
	duration, _, _ := unstructured.NestedString(request.Object, "spec", "duration")
	assert.Equal(t, "2160h0m0s", duration)
	assert.NotContains(t, string(mustJSON(t, request)), "PRIVATE KEY", "the key is never sent")
}

func TestIssueCertificateDeletesTheRequestOnceIssued(t *testing.T) {
	cluster, _ := issuingCluster(signedBy(t, newTestCA(t)))

	_, err := enroll.IssueCertificate(testContext(t), cluster, enroll.CertificateOptions{
		Namespace: "gavel", Issuer: "substrate-clients", Name: "captain-alice-1", CommonName: "alice@laptop", Lifetime: time.Hour,
	})
	require.NoError(t, err)

	_, err = cluster.Resource(enroll.CertificateRequests).Namespace("gavel").Get(testContext(t), "captain-alice-1", metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err), "the request is gone: %v", err)
}

func TestIssueCertificateSaysWhyCertManagerRefused(t *testing.T) {
	cluster, _ := issuingCluster(func(request *unstructured.Unstructured) {
		require.NoError(t, unstructured.SetNestedSlice(request.Object, []any{
			map[string]any{"type": "Denied", "status": "True", "reason": "PolicyDenied", "message": "no policy approves this request"},
		}, "status", "conditions"))
	})

	_, err := enroll.IssueCertificate(testContext(t), cluster, enroll.CertificateOptions{
		Namespace: "gavel", Issuer: "substrate-clients", Name: "captain-alice-1", CommonName: "alice@laptop", Lifetime: time.Hour,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "gavel/captain-alice-1")
	assert.Contains(t, err.Error(), "no policy approves this request")
	_, getErr := cluster.Resource(enroll.CertificateRequests).Namespace("gavel").Get(testContext(t), "captain-alice-1", metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(getErr), "a refused request is deleted too")
}

func TestServiceAccountUsesTheOneTheClusterHas(t *testing.T) {
	client := fake.NewClientset(&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "gavel", Name: "captain-alice"}})

	created, err := enroll.EnsureServiceAccount(testContext(t), client, "gavel", "captain-alice", false)
	require.NoError(t, err)
	assert.False(t, created)
}

func TestServiceAccountIsCreatedOnlyWhenAsked(t *testing.T) {
	client := fake.NewClientset()

	_, err := enroll.EnsureServiceAccount(testContext(t), client, "gavel", "captain-alice", false)
	require.Error(t, err)
	assert.Equal(t, "service account gavel/captain-alice doesn't exist: pass --create-service-account to create it", err.Error())

	created, err := enroll.EnsureServiceAccount(testContext(t), client, "gavel", "captain-alice", true)
	require.NoError(t, err)
	assert.True(t, created)
	account, err := client.CoreV1().ServiceAccounts("gavel").Get(testContext(t), "captain-alice", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "captain", account.Labels["app.kubernetes.io/managed-by"])
}

func TestMintTokenAsksForTheAudienceAndLifetimeAndSaysWhenItReallyExpires(t *testing.T) {
	capped := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	client := fake.NewClientset()
	var asked authenticationv1.TokenRequestSpec
	client.PrependReactor("create", "serviceaccounts", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "token" || action.(k8stesting.CreateAction).GetNamespace() != "gavel" {
			return false, nil, nil
		}
		request := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenRequest)
		asked = request.Spec
		request.Status = authenticationv1.TokenRequestStatus{Token: "minted", ExpirationTimestamp: metav1.NewTime(capped)}
		return true, request, nil
	})

	token, expires, err := enroll.MintToken(testContext(t), client, "gavel", "captain-alice", "api.ate-system.svc", 2160*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, "minted", token)
	assert.Equal(t, capped, expires, "the API server's expiry, not the one asked for")
	assert.Equal(t, []string{"api.ate-system.svc"}, asked.Audiences)
	assert.Equal(t, int64(2160*60*60), *asked.ExpirationSeconds)
}

// reviewingClient answers each SelfSubjectAccessReview with whether allowed allows it.
func reviewingClient(allowed func(authv1.ResourceAttributes) bool) *fake.Clientset {
	client := fake.NewClientset()
	client.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview)
		review.Status.Allowed = allowed(*review.Spec.ResourceAttributes)
		return true, review, nil
	})
	return client
}

func TestCheckPermissionsNamesEveryStepTheCallerCantTake(t *testing.T) {
	client := reviewingClient(func(attributes authv1.ResourceAttributes) bool {
		return attributes.Resource == "certificaterequests"
	})

	err := enroll.CheckPermissions(testContext(t), client, enroll.Permissions{
		Namespace: "gavel", ServiceAccount: "captain-alice", CreateServiceAccount: true,
		GrantAs: &enroll.ServiceAccountRef{Namespace: "ate-env", Name: "default"},
	})
	require.Error(t, err)
	for _, step := range []string{
		"get serviceaccounts captain-alice in gavel",
		"create serviceaccounts in gavel",
		"create serviceaccounts/token captain-alice in gavel",
		"create serviceaccounts/token default in ate-env",
	} {
		assert.Contains(t, err.Error(), step)
	}
	assert.NotContains(t, err.Error(), "certificaterequests")
}

func TestCheckPermissionsAsksOnlyForWhatThisEnrollmentDoes(t *testing.T) {
	var asked []authv1.ResourceAttributes
	client := reviewingClient(func(attributes authv1.ResourceAttributes) bool {
		asked = append(asked, attributes)
		return true
	})

	require.NoError(t, enroll.CheckPermissions(testContext(t), client, enroll.Permissions{Namespace: "gavel", ServiceAccount: "captain-alice"}))
	for _, attributes := range asked {
		assert.False(t, attributes.Resource == "serviceaccounts" && attributes.Verb == "create" && attributes.Subresource == "",
			"an account that isn't created needs no right to create one")
		assert.Equal(t, "gavel", attributes.Namespace, "no grant, no token for another account")
	}
}

func TestCheckPermissionsLetsAClusterThatServesNoReviewsTry(t *testing.T) {
	require.NoError(t, enroll.CheckPermissions(testContext(t), fake.NewClientset(), enroll.Permissions{Namespace: "gavel", ServiceAccount: "captain-alice"}))
}

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestCA(t *testing.T) *testCA {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "substrate-clients-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return &testCA{cert: cert, key: key}
}

func (ca *testCA) sign(t *testing.T, csr *x509.CertificateRequest) []byte {
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: csr.Subject,
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(2160 * time.Hour).Truncate(time.Second),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, csr.PublicKey, ca.key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func mustJSON(t *testing.T, object *unstructured.Unstructured) []byte {
	data, err := object.MarshalJSON()
	require.NoError(t, err)
	return data
}
