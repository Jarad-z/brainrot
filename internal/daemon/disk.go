package daemon

import (
	"os"
	"strconv"
)

const defaultMinFreeBytes = 5 << 30 // 5 GB

// minFreeBytes is computed at package init: BRAINROT_DAEMON_MIN_FREE_BYTES (in
// bytes) overrides the 5 GB default when set. Useful in dev when the workdir
// volume is tight.
var minFreeBytes = func() uint64 {
	if v := os.Getenv("BRAINROT_DAEMON_MIN_FREE_BYTES"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			return n
		}
	}
	return defaultMinFreeBytes
}()
