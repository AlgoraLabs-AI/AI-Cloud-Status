package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// rateLimitedServer answers the API with status and serves the web redirect
// and the download paths the fallback reads.
func rateLimitedServer(t *testing.T, status int, tag string, withSums bool) (*httptest.Server, string) {
	t.Helper()
	sum := sha256.Sum256([]byte("new binary"))
	hexsum := hex.EncodeToString(sum[:])
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+Repo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rate limit exceeded", status)
	})
	mux.HandleFunc("/"+Repo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/"+Repo+"/releases/tag/"+tag, http.StatusFound)
	})
	mux.HandleFunc("/"+Repo+"/releases/download/"+tag+"/"+sumsAsset, func(w http.ResponseWriter, r *http.Request) {
		if !withSums {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, "%s  %s\n", hexsum, AssetName())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	withTestAPI(t, srv)
	old := webBase
	webBase = srv.URL
	t.Cleanup(func() { webBase = old })
	return srv, hexsum
}

func TestCheckFallsBackToTheReleasePageWhenRateLimited(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		srv, hexsum := rateLimitedServer(t, status, "v9.9.9", true)
		rel, err := Check(context.Background(), "v1.0.0")
		if err != nil {
			t.Fatalf("HTTP %d: Check: %v", status, err)
		}
		if rel == nil || rel.Version != "v9.9.9" {
			t.Fatalf("HTTP %d: release = %+v, want v9.9.9", status, rel)
		}
		if rel.Sum != hexsum || rel.AssetURL != srv.URL+"/"+Repo+"/releases/download/v9.9.9/"+AssetName() {
			t.Errorf("HTTP %d: asset = %q sum %q, want the download path and its listed checksum", status, rel.AssetURL, rel.Sum)
		}
		if !strings.HasSuffix(rel.PageURL, "/releases/tag/v9.9.9") {
			t.Errorf("HTTP %d: page = %q", status, rel.PageURL)
		}
	}
}

func TestRateLimitFallbackIsSilentWhenUpToDate(t *testing.T) {
	rateLimitedServer(t, http.StatusForbidden, "v1.0.0", true)
	rel, err := Check(context.Background(), "v1.0.0")
	if err != nil || rel != nil {
		t.Errorf("Check = %+v, %v; want nothing to offer", rel, err)
	}
}

// Without a checksum the asset is not offered (the install rule), but the
// newer version still is, so the user can be pointed at the page.
func TestRateLimitFallbackWithoutSumsOffersOnlyThePage(t *testing.T) {
	rateLimitedServer(t, http.StatusForbidden, "v9.9.9", false)
	rel, err := Check(context.Background(), "v1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if rel == nil || rel.AssetURL != "" || rel.PageURL == "" {
		t.Errorf("release = %+v, want the version and page with no asset", rel)
	}
}

func TestOtherAPIErrorsDoNotFallBack(t *testing.T) {
	rateLimitedServer(t, http.StatusInternalServerError, "v9.9.9", true)
	if _, err := Check(context.Background(), "v1.0.0"); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("err = %v, want the API's HTTP 500", err)
	}
}
