package cli

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/enroll"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/schemaform"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	authentication "k8s.io/api/authentication/v1"
	authorization "k8s.io/api/authorization/v1"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"
)

var _ = Describe("substrate configure wizard token discovery", func() {
	DescribeTable("refreshes temporary credentials before the grant", func(ctx SpecContext, owner string, expiry time.Duration) {
		dir := GinkgoT().TempDir()
		target := substrate.Options{ControlTokenFile: filepath.Join(dir, "token")}
		token := substrateGrantToken{
			path: filepath.Join(dir, "grant-token"), expires: time.Now().Add(expiry),
			account: enroll.ServiceAccountRef{Namespace: "env", Name: "reader"},
		}
		kube := fake.NewClientset()
		kube.PrependReactor("create", "selfsubjectaccessreviews", func(action kt.Action) (bool, runtime.Object, error) {
			review := action.(kt.CreateAction).GetObject().(*authorization.SelfSubjectAccessReview)
			Expect(review.Spec.ResourceAttributes.Name).To(Equal(owner))
			review.Status.Allowed = true
			return true, review, nil
		})
		kube.PrependReactor("create", "serviceaccounts", func(action kt.Action) (bool, runtime.Object, error) {
			req := action.(kt.CreateAction).GetObject().(*authentication.TokenRequest)
			req.Status = authentication.TokenRequestStatus{Token: "fresh", ExpirationTimestamp: metav1.NewTime(time.Now().Add(10 * time.Minute))}
			return true, req, nil
		})
		Expect(token.authorize(ctx, kube, &target, enroll.ServiceAccountRef{Namespace: "env", Name: owner})).To(Succeed())
		Expect(os.ReadFile(target.ControlTokenFile)).To(Equal([]byte("fresh")))
		Expect(token.account.Name).To(Equal(owner))
	}, Entry("a different owner was selected", "grantor", 8*time.Minute),
		Entry("the reader credential is about to expire", "reader", 10*time.Second))

	DescribeTable("reads policies with the selected environment API account", func(ctx SpecContext, cancel, allowed bool, wantTokens int) {
		server := substratetest.Start(GinkgoTB())
		server.RefuseListTemplates = status.Error(codes.PermissionDenied, "list templates")
		server.PolicyBearer = "fixture-reader"
		server.SetRoleMembers("", map[string][]string{"owner": {substrate.ServiceAccountMember("env", "reader")}})
		target := server.Options()
		target.Atespace = "ate-env"
		dir := GinkgoT().TempDir()
		target.ControlTokenFile = filepath.Join(dir, "token")
		Expect(os.WriteFile(target.ControlTokenFile, []byte("machine"), 0600)).To(Succeed())
		kube := fake.NewClientset(&core.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "env-api", Namespace: "env", Labels: map[string]string{"app": "ate-env-api"}},
			Spec:       core.PodSpec{ServiceAccountName: "reader"},
		})
		kube.PrependReactor("create", "selfsubjectaccessreviews", func(action kt.Action) (bool, runtime.Object, error) {
			review := action.(kt.CreateAction).GetObject().(*authorization.SelfSubjectAccessReview)
			review.Status.Allowed = allowed
			return true, review, nil
		})
		minted := 0
		kube.PrependReactor("create", "serviceaccounts", func(action kt.Action) (bool, runtime.Object, error) {
			Expect(action.GetNamespace()).To(Equal("env"))
			Expect(action.GetSubresource()).To(Equal("token"))
			req := action.(kt.CreateAction).GetObject().(*authentication.TokenRequest)
			Expect(req.Spec.Audiences).To(Equal([]string{"api.ate-system.svc"}))
			Expect(*req.Spec.ExpirationSeconds).To(Equal(int64(600)))
			minted++
			req.Status = authentication.TokenRequestStatus{Token: server.PolicyBearer, ExpirationTimestamp: metav1.NewTime(time.Now().Add(10 * time.Minute))}
			return true, req, nil
		})
		wizard := substrateWizard{ask: func(_ context.Context, form clicky.PromptFormOptions) (map[string]any, error) {
			schema, err := schemaform.Parse(form.Schema)
			Expect(err).NotTo(HaveOccurred())
			switch {
			case schema.Properties["value"] != nil:
				return map[string]any{"value": true}, nil
			case schema.Properties["read-as"] != nil:
				Expect(form.Default["read-as"]).To(Equal("env/reader"))
				Expect(form.Title).To(ContainSubstring(target.Control))
				Expect(minted).To(BeZero())
				if cancel {
					return nil, clicky.ErrPromptCancelled
				}
				return form.Default, nil
			default:
				Expect(schema.Properties["grant-as"].Enum).To(Equal([]any{"env/reader"}))
				return map[string]any{"role": "editor", "grant-as": "env/reader"}, nil
			}
		}}
		grant, err := wizard.promptGrant(ctx, target, kube, "ci/runner")
		switch {
		case cancel:
			Expect(err).To(MatchError(clicky.ErrPromptCancelled))
		case !allowed:
			Expect(err).To(MatchError(ContainSubstring("cannot mint")))
		default:
			Expect(err).NotTo(HaveOccurred())
			_, err = grant.apply(ctx, kube, &target, substrate.ServiceAccountMember("ci", "runner"))
			Expect(err).NotTo(HaveOccurred())
			_, ok := server.AccessPolicy("ate-env")
			Expect(ok).To(BeTrue())
		}
		Expect(filepath.Join(dir, "grant-token")).NotTo(BeAnExistingFile())
		Expect(minted).To(Equal(wantTokens))
		Expect(os.ReadFile(target.ControlTokenFile)).To(Equal([]byte("machine")))
	}, Entry("reuses the temporary credential for the grant", false, true, 1),
		Entry("does not mint on cancellation", true, true, 0),
		Entry("refuses unauthorized minting", false, false, 0))
})
