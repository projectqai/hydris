//go:build !unix && !windows

package history

import "errors"

// fsSpace is not supported here; computeBudget falls back to the
// configured limit.
func fsSpace(string) (total, free uint64, err error) {
	return 0, 0, errors.ErrUnsupported
}
