//go:build !unix

package shellenv

import (
	"context"
	"errors"
)

// runShell is never reached outside Unix, where disabled is always true.
func runShell(ctx context.Context, shell, script string) ([]byte, error) {
	return nil, errors.New("shell de login indisponível neste sistema")
}
