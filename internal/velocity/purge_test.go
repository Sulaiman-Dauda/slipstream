package velocity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/slipstream-panel/slipstream/internal/state"
)

func TestCacheFilePathLayout(t *testing.T) {
	// levels=1:2 → …/<last-1-char>/<prev-2-chars>/<md5hex>
	key := CacheKey("https", "GET", "example.com", "/hello/", "")
	p := CacheFilePath("/var/cache/slipstream/example.com", key)

	dir1 := filepath.Base(filepath.Dir(filepath.Dir(p)))
	dir2 := filepath.Base(filepath.Dir(p))
	name := filepath.Base(p)
	if len(name) != 32 {
		t.Fatalf("expected md5 hex name, got %q", name)
	}
	if dir1 != name[31:] {
		t.Errorf("level1 dir %q != last char %q", dir1, name[31:])
	}
	if dir2 != name[29:31] {
		t.Errorf("level2 dir %q != chars 29..31 %q", dir2, name[29:31])
	}
}

func TestPurgeURLs(t *testing.T) {
	dir := t.TempDir()
	url := "https://example.com/2026/07/big-post/"
	p := CacheFilePath(dir, CacheKey("https", "GET", "example.com", "/2026/07/big-post/", ""))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("cached page"), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, err := PurgeURLs(dir, []string{url})
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("cache file still exists")
	}

	// Purging a cold URL is a no-op, not an error.
	removed, err = PurgeURLs(dir, []string{"https://example.com/cold/"})
	if err != nil || removed != 0 {
		t.Fatalf("cold purge: removed=%d err=%v", removed, err)
	}

	if _, err := PurgeURLs(dir, []string{"::not a url::"}); err == nil {
		t.Fatal("expected error for invalid url")
	}
}

// Browsers all send Accept-Encoding: gzip, so the copy they are served is the
// ".gz" one. A purge that misses it leaves the old page up for every visitor.
func TestPurgeURLsRemovesEveryEncoding(t *testing.T) {
	dir := t.TempDir()
	for _, enc := range Encodings {
		p := CacheFilePath(dir, CacheKey("https", "GET", "example.com", "/product/", enc))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("old price"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := PurgeURLs(dir, []string{"https://example.com/product/"})
	if err != nil || removed != 2 {
		t.Fatalf("removed = %d, err = %v; want both the plain and the gzip copy gone", removed, err)
	}
}

func TestPurgeAll(t *testing.T) {
	dir := t.TempDir()
	for _, uri := range []string{"/a/", "/b/", "/c/"} {
		p := CacheFilePath(dir, CacheKey("https", "GET", "x.com", uri, ""))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o644)
	}
	removed, err := PurgeAll(dir)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 3 {
		t.Fatalf("removed = %d, want 3", removed)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatal("cache dir not empty")
	}
}

func TestPolicyBypassRules(t *testing.T) {
	site := state.Site{Type: state.SiteWordPress, Profile: state.ProfileBalanced, Config: state.SiteConfig{CacheEnabled: true}}
	p := PolicyFor(site)
	if !p.Enabled {
		t.Fatal("expected enabled policy")
	}
	found := false
	for _, c := range p.BypassCookies {
		if c == "wordpress_logged_in_" {
			found = true
		}
	}
	if !found {
		t.Error("missing logged-in cookie bypass")
	}

	site.Config.CacheEnabled = false
	if PolicyFor(site).Enabled {
		t.Error("disabled cache must yield disabled policy")
	}
}

// A page nginx keeps serving stale is only bounded by its age on disk.
func TestRemoveOlderThan(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, age time.Duration) string {
		p := filepath.Join(dir, "a", "bc", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("page"), 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old, fresh := write("old", 2*time.Hour), write("fresh", 30*time.Minute)
	if n, err := RemoveOlderThan(dir, time.Hour); err != nil || n != 1 {
		t.Fatalf("removed %d, err %v; want 1", n, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("the old page is still there")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("the fresh page was removed")
	}
	if _, err := RemoveOlderThan(filepath.Join(dir, "missing"), time.Hour); err != nil {
		t.Errorf("a site with no cache yet: %v", err)
	}
}

// A site not re-rendered since the upgrade still stores under the old key.
func TestPurgeURLsRemovesUnversionedKeys(t *testing.T) {
	dir := t.TempDir()
	p := CacheFilePath(dir, "httpsGETexample.com/a/.gz")
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := PurgeURLs(dir, []string{"https://example.com/a/"}); err != nil || n != 1 {
		t.Fatalf("removed %d, err %v; want 1", n, err)
	}
}

// nginx's user owns the folders inside the cache, and the sweep runs as root.
func TestRemoveOlderThanDoesNotFollowSymlinks(t *testing.T) {
	outside, dir := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(victim, old, old); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "a")
	if err := os.Mkdir(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	oldPage := func(name string) {
		t.Helper()
		p := filepath.Join(folder, name)
		if err := errors.Join(os.WriteFile(p, nil, 0o600), os.Chtimes(p, old, old)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3000 {
		oldPage(fmt.Sprintf("%05d", i))
	}
	// Named to be visited last, so the swap below lands while the walk is inside.
	oldPage("victim")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, err := os.Stat(filepath.Join(folder, "00000")); os.IsNotExist(err) {
				break
			}
		}
		if err := errors.Join(os.Rename(folder, filepath.Join(dir, "moved")), os.Symlink(outside, folder)); err != nil {
			t.Error(err)
		}
	}()
	// The swap under the walk may make it fail; only the file outside matters here.
	_, _ = RemoveOlderThan(dir, time.Hour)
	<-done
	if _, err := os.Stat(victim); err != nil {
		t.Fatal("the sweep deleted a file outside the cache")
	}
}
