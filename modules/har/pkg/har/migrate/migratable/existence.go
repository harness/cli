package migratable

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/rs/zerolog"

	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
)

// existenceCheckBackoff is the base wait before each retry: exponential, with up to 50% jitter added
// when used so parallel checks do not retry in step. Jitter only lengthens a wait, never shortens it.
var existenceCheckBackoff = []time.Duration{2 * time.Second, 4 * time.Second}

// checkExistsWithRetry retries a destination existence check. A returned error means
// existence is unknown: callers must record a failure rather than upload, because a
// re-upload silently overwrites the destination artifact.
func checkExistsWithRetry[T any](ctx context.Context, logger zerolog.Logger, check func() (T, error)) (T, error) {
	result, err := check()
	for _, base := range existenceCheckBackoff {
		if err == nil || isPermanentCheckError(err) {
			return result, err
		}
		wait := base + rand.N(base/2+1)
		logger.Warn().Err(err).Msgf("Destination existence check failed, retrying in %s", wait)
		select {
		case <-ctx.Done():
			return result, err
		case <-time.After(wait):
		}
		result, err = check()
	}
	return result, err
}

// isPermanentCheckError reports a failure a retry cannot fix: a 4xx response, or an error
// the producer already retried. Errors without a status code (timeouts, connection
// resets) are treated as transient.
func isPermanentCheckError(err error) bool {
	if errors.Is(err, types.ErrRetriesExhausted) {
		return true
	}
	code := 0
	var statusErr *types.StatusError
	var ociErr *transport.Error
	switch {
	case errors.As(err, &statusErr):
		code = statusErr.StatusCode
	case errors.As(err, &ociErr):
		code = ociErr.StatusCode
	}
	return types.PermanentStatus(code)
}

func existenceCheckError(err error) error {
	return fmt.Errorf("destination existence check failed, not uploading: %w", err)
}
