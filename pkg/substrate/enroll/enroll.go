// Package enroll gets a machine what it needs to reach a substrate behind a client-certificate
// gateway: a certificate from the cluster's cert-manager for a key that never leaves the machine,
// and a service account to act as, checking first that the caller may do every step.
package enroll

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// CertificateRequests are cert-manager's certificate requests. Captain reads them untyped rather
// than taking cert-manager's Go module for one resource.
var CertificateRequests = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificaterequests"}

// managedBy is the label key and value on what enrolling creates in the cluster.
const managedBy, captain = "app.kubernetes.io/managed-by", "captain"

// CertificateOptions says which cert-manager issuer signs the certificate, and for whom.
type CertificateOptions struct {
	// Namespace holds Issuer, a cert-manager Issuer, and the request made to it, called Name.
	Namespace, Issuer, Name string
	// CommonName is who the certificate says it is, as the gateway logs it.
	CommonName string
	// Lifetime is how long the certificate is asked to last; the issuer may cap it.
	Lifetime time.Duration
}

// Certificate is a client certificate and its private key, PEM-encoded, and when it expires.
type Certificate struct {
	Cert, Key []byte
	NotAfter  time.Time
}

// IssueCertificate makes a key here, asks the issuer to sign a certificate for it, and returns
// both once cert-manager has. Only the certificate request leaves the machine, and the request is
// deleted however it ended.
func IssueCertificate(ctx context.Context, cluster dynamic.Interface, options CertificateOptions) (Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Certificate{}, fmt.Errorf("make a key: %w", err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: options.CommonName}}, key)
	if err != nil {
		return Certificate{}, fmt.Errorf("make a certificate request: %w", err)
	}
	requests := cluster.Resource(CertificateRequests).Namespace(options.Namespace)
	name := options.Namespace + "/" + options.Name
	request := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1",
		"kind":       "CertificateRequest",
		"metadata":   map[string]any{"name": options.Name, "namespace": options.Namespace, "labels": map[string]any{managedBy: captain}},
		"spec": map[string]any{
			"request":   base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr})),
			"issuerRef": map[string]any{"name": options.Issuer, "kind": "Issuer", "group": "cert-manager.io"},
			"usages":    []any{"client auth"},
			"duration":  options.Lifetime.String(),
		},
	}}
	if _, err := requests.Create(ctx, request, metav1.CreateOptions{}); err != nil {
		return Certificate{}, fmt.Errorf("create certificate request %s: %w", name, err)
	}
	defer func() {
		// The request has done its work, or failed; the certificate outlives it.
		_ = requests.Delete(context.WithoutCancel(ctx), options.Name, metav1.DeleteOptions{})
	}()
	certPEM, err := issued(ctx, requests, options.Name)
	if err != nil {
		return Certificate{}, fmt.Errorf("certificate request %s: %w", name, err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return Certificate{}, fmt.Errorf("certificate request %s: the issued certificate isn't PEM", name)
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return Certificate{}, fmt.Errorf("certificate request %s: %w", name, err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return Certificate{}, fmt.Errorf("encode the key: %w", err)
	}
	return Certificate{Cert: certPEM, Key: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), NotAfter: leaf.NotAfter}, nil
}

// issued waits for cert-manager to issue the request, returning the certificate, or why it
// refused or failed it.
func issued(ctx context.Context, requests dynamic.ResourceInterface, name string) ([]byte, error) {
	for {
		request, err := requests.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		if encoded, _, _ := unstructured.NestedString(request.Object, "status", "certificate"); encoded != "" {
			return base64.StdEncoding.DecodeString(encoded)
		}
		if err := refused(request); err != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("not issued: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// refused is why cert-manager won't issue request: denied by its approver, invalid, or failed.
func refused(request *unstructured.Unstructured) error {
	conditions, _, _ := unstructured.NestedSlice(request.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, _ := raw.(map[string]any)
		kind, _ := condition["type"].(string)
		state, _ := condition["status"].(string)
		reason, _ := condition["reason"].(string)
		message, _ := condition["message"].(string)
		switch {
		case state == "True" && (kind == "Denied" || kind == "InvalidRequest"),
			kind == "Ready" && state == "False" && (reason == "Failed" || reason == "Denied"):
			return fmt.Errorf("%s (%s): %s", strings.ToLower(kind), reason, message)
		}
	}
	return nil
}

// EnsureServiceAccount makes sure namespace/name exists, creating it only when create says to,
// and reports whether it did, so an account is made only on purpose and never by a typo.
func EnsureServiceAccount(ctx context.Context, client kubernetes.Interface, namespace, name string, create bool) (bool, error) {
	accounts := client.CoreV1().ServiceAccounts(namespace)
	_, err := accounts.Get(ctx, name, metav1.GetOptions{})
	if err == nil {
		return false, nil
	}
	if !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("read service account %s/%s: %w", namespace, name, err)
	}
	if !create {
		return false, fmt.Errorf("service account %s/%s doesn't exist: pass --create-service-account to create it", namespace, name)
	}
	account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: map[string]string{managedBy: captain}}}
	if _, err := accounts.Create(ctx, account, metav1.CreateOptions{}); err != nil {
		return false, fmt.Errorf("create service account %s/%s: %w", namespace, name, err)
	}
	return true, nil
}

// MintToken mints a token of namespace/name's for audience, asking for it to last lifetime, and
// returns it with when it expires, which the API server may have made sooner.
func MintToken(ctx context.Context, client kubernetes.Interface, namespace, name, audience string, lifetime time.Duration) (string, time.Time, error) {
	seconds := int64(lifetime.Seconds())
	request := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{audience}, ExpirationSeconds: &seconds}}
	minted, err := client.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, name, request, metav1.CreateOptions{})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("mint a token of service account %s/%s: %w", namespace, name, err)
	}
	if minted.Status.Token == "" {
		return "", time.Time{}, fmt.Errorf("mint a token of service account %s/%s: the API server returned none", namespace, name)
	}
	return minted.Status.Token, minted.Status.ExpirationTimestamp.Time, nil
}

// ServiceAccountRef names a service account.
type ServiceAccountRef struct{ Namespace, Name string }

func (account ServiceAccountRef) tokenAccess() authv1.ResourceAttributes {
	return authv1.ResourceAttributes{Namespace: account.Namespace, Resource: "serviceaccounts", Subresource: "token", Verb: "create", Name: account.Name}
}

func (account ServiceAccountRef) CanMintToken(ctx context.Context, client kubernetes.Interface) (bool, error) {
	step := account.tokenAccess()
	review, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx,
		&authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &step}}, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	if review.Status.EvaluationError != "" {
		return false, errors.New(review.Status.EvaluationError)
	}
	return review.Status.Allowed, nil
}

// Permissions is what an enrollment does in the cluster, for CheckPermissions to check.
type Permissions struct {
	// Namespace holds the issuer, its requests, and ServiceAccount.
	Namespace, ServiceAccount string
	// CreateServiceAccount creates ServiceAccount when it is missing.
	CreateServiceAccount bool
	// GrantAs, when set, is the account whose token grants ServiceAccount its role in substrate.
	GrantAs *ServiceAccountRef
}

// CheckPermissions refuses an enrollment the caller can't finish, naming every step it may not
// take, so nothing is made in the cluster for one that would stop halfway. A cluster that won't
// answer access reviews isn't taken as refusing: the steps themselves will say.
func CheckPermissions(ctx context.Context, client kubernetes.Interface, permissions Permissions) error {
	steps := []authv1.ResourceAttributes{
		{Namespace: permissions.Namespace, Group: CertificateRequests.Group, Resource: CertificateRequests.Resource, Verb: "create"},
		{Namespace: permissions.Namespace, Group: CertificateRequests.Group, Resource: CertificateRequests.Resource, Verb: "get"},
		{Namespace: permissions.Namespace, Group: CertificateRequests.Group, Resource: CertificateRequests.Resource, Verb: "delete"},
		{Namespace: permissions.Namespace, Resource: "serviceaccounts", Verb: "get", Name: permissions.ServiceAccount},
	}
	if permissions.CreateServiceAccount {
		steps = append(steps, authv1.ResourceAttributes{Namespace: permissions.Namespace, Resource: "serviceaccounts", Verb: "create"})
	}
	steps = append(steps, ServiceAccountRef{Namespace: permissions.Namespace, Name: permissions.ServiceAccount}.tokenAccess())
	if grantAs := permissions.GrantAs; grantAs != nil {
		steps = append(steps, grantAs.tokenAccess())
	}
	var denied []string
	for _, step := range steps {
		review, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx,
			&authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &step}}, metav1.CreateOptions{})
		if err != nil {
			return nil //nolint:nilerr // a cluster that answers no reviews hasn't refused anything
		}
		if !review.Status.Allowed {
			denied = append(denied, describe(step))
		}
	}
	if len(denied) > 0 {
		return errors.New("your kubeconfig may not: " + strings.Join(denied, ", "))
	}
	return nil
}

// describe is a step as "verb resource[/subresource] [name] in namespace".
func describe(step authv1.ResourceAttributes) string {
	resource := step.Resource
	if step.Group != "" {
		resource += "." + step.Group
	}
	if step.Subresource != "" {
		resource += "/" + step.Subresource
	}
	if step.Name != "" {
		resource += " " + step.Name
	}
	return step.Verb + " " + resource + " in " + step.Namespace
}
