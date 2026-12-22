// Only Redacted values, which this package alone can build, may ever leave the process.
package judgment

import "context"

type OptIn interface {
	JudgmentsEnabled(ctx context.Context, principalID string) (bool, error)
}
