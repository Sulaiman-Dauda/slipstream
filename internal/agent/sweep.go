package agent

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/slipstream-panel/slipstream/internal/velocity"
)

var cachePathRe = regexp.MustCompile(`(?m)^fastcgi_cache_path (\S+) [^;]*\binactive=(\d+)s`)

// SweepCaches removes, every five minutes, pages older than their site's TTL
// plus its stale window. It never returns.
func (a *Agent) SweepCaches() {
	for {
		time.Sleep(5 * time.Minute)
		a.sweepCachesOnce()
	}
}

// sweepCachesOnce reads each site's limit from its rendered zone file, because
// the agent keeps no record of sites.
func (a *Agent) sweepCachesOnce() {
	zones, _ := filepath.Glob(filepath.Join(a.Paths.NginxConfDir, "slipstream-cache-*.conf"))
	for _, zone := range zones {
		conf, err := os.ReadFile(zone) //nolint:gosec // G304: globbed from the root-owned nginx directory
		if err != nil {
			continue
		}
		m := cachePathRe.FindStringSubmatch(string(conf))
		if m == nil {
			continue
		}
		dir := filepath.Clean(m[1])
		// Files are deleted as root, so never outside the cache root.
		if filepath.Dir(dir) != filepath.Clean(a.Paths.CacheRoot) {
			a.Log.Warn("cache sweep skipped a directory outside the cache root", "zone", zone, "dir", dir)
			continue
		}
		secs, err := strconv.Atoi(m[2])
		if err != nil || secs <= 0 {
			continue
		}
		if _, err := velocity.RemoveOlderThan(dir, time.Duration(secs)*time.Second); err != nil {
			a.Log.Error("cache sweep failed", "dir", dir, "err", err)
		}
	}
}
