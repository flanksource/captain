package substrate

import (
	"context"
	"fmt"
	"slices"

	ateapipb "github.com/flanksource/captain/pkg/substrate/internal/ateapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (c *Client) ListAtespaces(ctx context.Context) ([]string, error) {
	names, err := list(func(token string) ([]string, string, error) {
		page, err := c.control.ListAtespaces(ctx, &ateapipb.ListAtespacesRequest{
			Options: &ateapipb.ListOptions{PageSize: listPageSize, PageToken: token},
		})
		if err != nil {
			return nil, "", fmt.Errorf("list atespaces: %w", err)
		}
		var names []string
		for _, space := range page.GetAtespaces() {
			names = append(names, space.GetMetadata().GetName())
		}
		return names, page.GetNextPageToken(), nil
	})
	slices.Sort(names)
	return names, err
}

type MissingAtespaceError struct {
	Name      string
	Available []string
}

func (e *MissingAtespaceError) Error() string {
	return fmt.Sprintf("atespace %q does not exist; select an existing --atespace (available: %v)", e.Name, e.Available)
}

func (c *Client) checkAtespace(ctx context.Context, ref *ateapipb.ObjectRef) error {
	_, err := c.control.GetAtespace(ctx, &ateapipb.GetAtespaceRequest{Atespace: ref})
	if status.Code(err) != codes.NotFound {
		if err != nil {
			return fmt.Errorf("verify atespace %q: %w", ref.Name, err)
		}
		return nil
	}
	names, err := c.ListAtespaces(ctx)
	if err != nil {
		return fmt.Errorf("atespace %q does not exist; specify an existing --atespace (%w)", ref.Name, err)
	}
	return &MissingAtespaceError{Name: ref.Name, Available: names}
}
