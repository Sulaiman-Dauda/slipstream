package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/slipstream-panel/slipstream/internal/engine"
	"github.com/slipstream-panel/slipstream/internal/engine/nginx"
	"github.com/slipstream-panel/slipstream/internal/state"
	"github.com/slipstream-panel/slipstream/internal/velocity"
)

// The sweep reads the limit from the zone file the renderer writes, so this
// uses a rendered one: a change to its format must fail here.
func TestSweepUsesTheRenderedLimitAndStaysInTheCacheRoot(t *testing.T) {
	a, _ := testAgent(t)
	outside := t.TempDir()
	inside := filepath.Join(a.Paths.CacheRoot, "shop.example.com")
	for id, dir := range map[int64]string{1: inside, 2: outside} {
		site := state.Site{ID: id, Domain: "shop.example.com", Type: state.SiteWordPress,
			Profile: state.ProfileBalanced, Config: state.SiteConfig{CacheEnabled: true}}
		files, err := nginx.Renderer{ConfDir: a.Paths.NginxConfDir, SitesDir: a.Paths.NginxSites}.SiteFiles(engine.Input{
			Site: site, Policy: velocity.PolicyFor(site), CacheDir: dir, PHPSocket: "/run/x.sock"})
		if err != nil {
			t.Fatal(err)
		}
		for p, body := range files {
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	page := func(dir, name string, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Balanced: 10 minutes fresh plus 2 hours stale.
	old, stale := page(inside, "old", 3*time.Hour), page(inside, "stale", 2*time.Hour)
	other := page(outside, "other", 3*time.Hour)
	a.sweepCachesOnce()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("a page past its stale window was kept")
	}
	if _, err := os.Stat(stale); err != nil {
		t.Error("a page inside its stale window was removed")
	}
	if _, err := os.Stat(other); err != nil {
		t.Error("the sweep deleted outside the cache root")
	}
}

// PHP was already building the page from the old content when the purge came, so
// it is stored just after. The repeat has to remove it.
func TestPurgeRepeatsForAPageStoredJustAfter(t *testing.T) {
	a, _ := testAgent(t)
	was := repeatPurgeAfter
	repeatPurgeAfter = 50 * time.Millisecond
	defer func() { repeatPurgeAfter = was }()
	dir := filepath.Join(a.Paths.CacheRoot, "shop.example.com")
	for _, urls := range [][]string{nil, {"https://shop.example.com/product/"}} {
		if _, err := a.purge(dir, urls); err != nil {
			t.Fatal(err)
		}
		page := cachePathForTest(dir, "https://shop.example.com/product/")
		if err := os.MkdirAll(filepath.Dir(page), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(page, []byte("old price"), 0o600); err != nil {
			t.Fatal(err)
		}
		gone := false
		for i := 0; i < 100 && !gone; i++ {
			time.Sleep(10 * time.Millisecond)
			_, err := os.Stat(page)
			gone = os.IsNotExist(err)
		}
		if !gone {
			t.Errorf("purge of %v left the old page in the cache", urls)
		}
	}
}
