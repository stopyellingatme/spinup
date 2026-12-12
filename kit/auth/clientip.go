package auth

import (
	"fmt"

	"github.com/stopyellingatme/spinup/kit/internal/ratelimit"
)

type proxySet = ratelimit.ProxySet

func parseProxySet(items []string) (proxySet, error) {
	set, err := ratelimit.ParseProxySet(items)
	if err != nil {
		return set, fmt.Errorf("auth: cannot start: %w", err)
	}
	return set, nil
}
