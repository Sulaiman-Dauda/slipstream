package velocity

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Nginx cache entries are files named by the MD5 of the cache key, laid out
// under levels=1:2 directories. Deleting the file invalidates the entry —
// no third-party purge module required, and the agent (root) can purge any
// exact URL in microseconds.

// Encodings are the values $slip_enc takes in the rendered nginx config, and
// so the suffixes one page can be stored under: plain, and gzip, which is the
// one every browser gets. A purge must remove each of them.
var Encodings = []string{"", ".gz"}

const keyVersion = "v2"

// CacheKey builds the cache key matching the rendered fastcgi_cache_key
// "v2$scheme$request_method$host$request_uri$slip_enc". The version keeps
// apart pages stored under older rules: during an upgrade nginx's outgoing
// workers can still store one after the cache was emptied. Raise it whenever the
// rules for what may be stored get stricter.
func CacheKey(scheme, method, host, requestURI, encoding string) string {
	return keyVersion + scheme + method + host + requestURI + encoding
}

// CacheFilePath returns the on-disk path of a cache entry for the given key
// inside cacheDir, assuming levels=1:2 (Slipstream's rendered layout).
func CacheFilePath(cacheDir, key string) string {
	sum := md5.Sum([]byte(key))
	h := hex.EncodeToString(sum[:])
	l1 := h[len(h)-1:]
	l2 := h[len(h)-3 : len(h)-1]
	return filepath.Join(cacheDir, l1, l2, h)
}

// RepeatPurgeAfter is how long after a purge the same purge runs again. A page
// PHP was already building when the content changed is stored after the first
// one, and would stay for its full TTL. WordPress also announces a changed post
// before it saves the fields, such as a price, that go with it.
const RepeatPurgeAfter = 5 * time.Second

// PurgeURLs removes the cache entries for the given absolute URLs (plain and
// gzip copies, GET and HEAD, under both http and https). It
// returns how many entries existed and were removed.
func PurgeURLs(cacheDir string, urls []string) (int, error) {
	removed := 0
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return removed, fmt.Errorf("invalid purge url %q", raw)
		}
		requestURI := u.RequestURI()
		// Purge both schemes: the cache key includes $scheme and a site can
		// be warmed on either during redirects.
		for _, scheme := range []string{"https", "http"} {
			for _, method := range []string{"GET", "HEAD"} {
				for _, enc := range Encodings {
					key := CacheKey(scheme, method, u.Host, requestURI, enc)
					// Without the version too: a site not yet re-rendered after an
					// upgrade still stores under the key v0.2.5 used.
					for _, k := range []string{key, strings.TrimPrefix(key, keyVersion)} {
						if err := os.Remove(CacheFilePath(cacheDir, k)); err == nil {
							removed++
						} else if !os.IsNotExist(err) {
							return removed, fmt.Errorf("purge %s: %w", raw, err)
						}
					}
				}
			}
		}
	}
	return removed, nil
}

// PurgeAll empties a site's entire cache directory. Used for full
// invalidation events (theme change, plugin update, purge-all button).
func PurgeAll(cacheDir string) (int, error) {
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		p := filepath.Join(cacheDir, e.Name())
		// Count files for reporting before removing the level directory.
		filepath.Walk(p, func(_ string, info os.FileInfo, err error) error {
			if err == nil && info != nil && !info.IsDir() {
				removed++
			}
			return nil
		})
		if err := os.RemoveAll(p); err != nil {
			return removed, err
		}
	}
	return removed, nil
}

// RemoveOlderThan deletes cache entries stored more than maxAge ago and returns
// how many. nginx serves an expired page while it fetches a new one, and if the
// new one may not be stored the old one stays, however long it keeps being
// visited. This is what bounds that.
//
// It runs as root in directories nginx's own user can write to, so everything
// goes through os.Root: a folder swapped for a symlink cannot lead it outside.
func RemoveOlderThan(cacheDir string, maxAge time.Duration) (int, error) {
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	root, err := os.OpenRoot(cacheDir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			// nginx removes entries while this walks, so a missing one is normal.
			if err == nil || os.IsNotExist(err) {
				return nil
			}
			return err
		}
		info, err := d.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			return nil
		}
		if root.Remove(p) == nil {
			removed++
		}
		return nil
	})
	return removed, err
}

// SanitizeCacheDirName converts a domain into a safe cache directory name.
func SanitizeCacheDirName(domain string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		default:
			return '_'
		}
	}, domain)
}
