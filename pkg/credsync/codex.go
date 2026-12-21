package credsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	core "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/util/retry"
)

const (
	CodexAuthFile = "auth.json"
	writeBack     = "captain.flanksource.com/write-back"
	codexOwner    = "captain.flanksource.com/codex-run"
)

// CodexAuth holds a dedicated, single-writer login separate from published CLI snapshots.
type CodexAuth struct {
	Secrets core.SecretInterface
	Name    string
}

type CodexSession struct {
	File     []byte
	auth     CodexAuth
	owner    string
	original *corev1.Secret
}

func codexAccount(data []byte) (string, error) {
	var file struct {
		Mode   string `json:"auth_mode"`
		Tokens struct {
			Account string `json:"account_id"`
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
			ID      string `json:"id_token"`
		} `json:"tokens"`
	}
	if json.Unmarshal(data, &file) != nil || (file.Mode != "" && file.Mode != "chatgpt") {
		return "", errors.New("expected a ChatGPT login in auth.json")
	}
	for _, value := range []string{file.Tokens.Account, file.Tokens.Access, file.Tokens.Refresh, file.Tokens.ID} {
		if strings.TrimSpace(value) == "" {
			return "", errors.New("auth.json requires account_id, id_token, access_token and refresh_token from a dedicated Codex login")
		}
	}
	return file.Tokens.Account, nil
}

func (a CodexAuth) load(ctx context.Context) (*corev1.Secret, error) {
	secret, err := a.Secrets.Get(ctx, a.Name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read Codex Secret %s: %w", a.Name, err)
	}
	if secret.Immutable != nil && *secret.Immutable {
		return nil, errors.New("cannot update an immutable Codex Secret")
	}
	if owner := secret.Annotations[codexOwner]; owner != "" {
		return nil, fmt.Errorf("login in Codex Secret %s in use by run %s", a.Name, owner)
	}
	if _, err := codexAccount(secret.Data[CodexAuthFile]); err != nil {
		return nil, err
	}
	return secret, nil
}

func checkWriteBack(secret *corev1.Secret) error {
	if secret.Annotations[writeBack] != CodexAuthFile {
		return fmt.Errorf("set %s=%s on Secret %s/%s during Codex setup", writeBack, CodexAuthFile, secret.Namespace, secret.Name)
	}
	return nil
}

func (a CodexAuth) available(ctx context.Context) (*corev1.Secret, error) {
	secret, err := a.load(ctx)
	if err != nil {
		return nil, err
	}
	return secret, checkWriteBack(secret)
}

// Inspect reads the access credential without claiming the login or exposing its refresh token.
func (a CodexAuth) Inspect(ctx context.Context) (account, access string, err error) {
	secret, err := a.available(ctx)
	if err != nil {
		return "", "", err
	}
	var file struct {
		Tokens struct {
			Account string `json:"account_id"`
			Access  string `json:"access_token"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(secret.Data[CodexAuthFile], &file); err != nil {
		return "", "", err
	}
	return file.Tokens.Account, file.Tokens.Access, nil
}

func (a CodexAuth) SaveLogin(ctx context.Context, data []byte) error {
	account, err := codexAccount(data)
	if err != nil {
		return err
	}
	secret, err := a.available(ctx)
	if err == nil {
		existing, err := codexAccount(secret.Data[CodexAuthFile])
		if err != nil {
			return err
		}
		if existing != account {
			return fmt.Errorf("cannot renew Codex Secret %s for another account, use a different Secret", a.Name)
		}
		secret.Data[CodexAuthFile] = data
		if _, err := a.Secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("renew Codex Secret %s: %w", a.Name, err)
		}
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	_, err = a.Secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: a.Name, Annotations: map[string]string{writeBack: CodexAuthFile}},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{CodexAuthFile: data},
	}, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create dedicated Codex Secret %s: %w", a.Name, err)
	}
	return nil
}

func (a CodexAuth) EnableWriteBack(ctx context.Context) error {
	secret, err := a.load(ctx)
	if err != nil {
		return err
	}
	if _, ok := secret.Annotations[writeBack]; ok {
		return checkWriteBack(secret)
	}
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	secret.Annotations[writeBack] = CodexAuthFile
	if _, err := a.Secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("annotate Codex Secret %s: %w", a.Name, err)
	}
	return nil
}

// Acquire uses the Secret resourceVersion to claim the login before any runner sees it.
// A crashed runner must be checked before an operator clears its claim.
func (a CodexAuth) Acquire(ctx context.Context, run string) (*CodexSession, error) {
	if run == "" {
		return nil, errors.New("claiming a Codex login requires a run ID")
	}
	secret, err := a.available(ctx)
	if err != nil {
		return nil, err
	}
	secret.Annotations[codexOwner] = run
	claimed, err := a.Secrets.Update(ctx, secret, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("claim Codex Secret %s: %w", a.Name, err)
	}
	return &CodexSession{auth: a, owner: run, original: claimed, File: bytes.Clone(claimed.Data[CodexAuthFile])}, nil
}

// Finish saves the whole file and removes the claim in the same versioned write.
// Nil releases a claim when the file could not be installed.
func (s *CodexSession) Finish(ctx context.Context, data []byte) error {
	before := s.original.Data[CodexAuthFile]
	var invalid error
	if data != nil {
		account, err := codexAccount(data)
		original, originalErr := codexAccount(before)
		switch {
		case err != nil || originalErr != nil:
			invalid = errors.Join(err, originalErr)
		case account != original:
			invalid = errors.New("refusing to replace Codex login with another account")
		}
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := s.auth.Secrets.Get(ctx, s.auth.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if current.UID != s.original.UID || current.Annotations[codexOwner] != s.owner {
			return errors.New("ownership of the Codex Secret changed during run")
		}
		if err := checkWriteBack(current); err != nil {
			invalid = err
		} else if !bytes.Equal(current.Data[CodexAuthFile], before) {
			invalid = errors.New("login in the Codex Secret changed during run, refusing to overwrite")
		}
		if invalid == nil && data != nil {
			current.Data[CodexAuthFile] = data
		}
		delete(current.Annotations, codexOwner)
		_, err = s.auth.Secrets.Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return fmt.Errorf("save and unlock Codex Secret %s for run %s: %w", s.auth.Name, s.owner, err)
	}
	return invalid
}
