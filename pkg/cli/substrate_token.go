package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/enroll"
	"github.com/flanksource/clicky"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// A grant token belongs to one enrollment's private staging directory.
type substrateGrantToken struct {
	account enroll.ServiceAccountRef
	expires time.Time
	path    string
}

func (t *substrateGrantToken) authorize(ctx context.Context, kube kubernetes.Interface, target *substrate.Options, account enroll.ServiceAccountRef) error {
	if target.ControlTokenFile == "" {
		return fmt.Errorf("missing staged machine token")
	}
	path := filepath.Join(filepath.Dir(target.ControlTokenFile), "grant-token")
	if t.path == path && t.account == account && time.Until(t.expires) > 30*time.Second {
		target.ControlTokenFile = path
		return nil
	}
	allowed, err := account.CanMintToken(ctx, kube)
	if err != nil {
		return fmt.Errorf("check token permission for %s/%s: %w", account.Namespace, account.Name, err)
	}
	if !allowed {
		return fmt.Errorf("your Kubernetes context cannot mint a token for %s/%s", account.Namespace, account.Name)
	}
	token, expires, err := enroll.MintToken(ctx, kube, account.Namespace, account.Name, substrateAudience, 10*time.Minute)
	if err != nil {
		return err
	}
	if err := writePrivate(path, []byte(token)); err != nil {
		return err
	}
	*t = substrateGrantToken{account: account, expires: expires, path: path}
	target.ControlTokenFile = path
	return nil
}

func (w substrateWizard) policyReader(ctx context.Context, kube kubernetes.Interface, control string) (*enroll.ServiceAccountRef, error) {
	pods, err := kube.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: "app=ate-env-api"})
	if err != nil && !apierrors.IsForbidden(err) {
		return nil, fmt.Errorf("discover environment API service accounts: %w", err)
	}
	var accounts []string
	if err == nil {
		for _, pod := range pods.Items {
			if pod.DeletionTimestamp == nil && pod.Spec.ServiceAccountName != "" {
				accounts = append(accounts, pod.Namespace+"/"+pod.Spec.ServiceAccountName)
			}
		}
	}
	slices.Sort(accounts)
	accounts = slices.Compact(accounts)
	field := map[string]any{
		"type": "string", "title": "Read policies as", "pattern": `^[^/\s]+/[^/\s]+$`,
		"description": "Service account with policy access (namespace/name)",
	}
	defaults := map[string]any{}
	if len(accounts) == 1 {
		defaults["read-as"] = accounts[0]
	} else if len(accounts) > 1 {
		field["enum"] = accounts
	}
	schema, err := json.Marshal(map[string]any{
		"type": "object", "required": []string{"read-as"}, "properties": map[string]any{"read-as": field},
	})
	if err != nil {
		return nil, err
	}
	answer, err := w.ask(ctx, clicky.PromptFormOptions{
		Title: "Read access policies with a 10-minute token for " + control, Schema: schema, Default: defaults,
	})
	if err != nil {
		return nil, err
	}
	ref, _ := answer["read-as"].(string)
	return parseServiceAccountRef(ref)
}
