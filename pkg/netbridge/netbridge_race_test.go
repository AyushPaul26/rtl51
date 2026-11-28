//go:build race

package netbridge

import "time"

func init() {
	httpClientTimeout = 60 * time.Second
}
