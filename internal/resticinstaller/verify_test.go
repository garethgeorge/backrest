package resticinstaller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVerifySHA256SumAndGetURL(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	sums := []byte(a + "  r.bz2\n" + b + " *r_arm.bz2\n")
	if verifySHA256Sum(sums, "r.bz2", a) != nil || verifySHA256Sum(sums, "r_arm.bz2", strings.ToUpper(b)) != nil {
		t.Fatal("expected valid checksums to pass")
	}
	if verifySHA256Sum(sums, "r.bz2", b) == nil || verifySHA256Sum(sums, "other.bz2", a) == nil || verifySHA256Sum(sums, "r.bz2", "bad") == nil {
		t.Fatal("expected invalid checksums to fail")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ok" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	if got, err := getURL(srv.URL + "/ok"); err != nil || string(got) != "ok" {
		t.Fatalf("getURL(/ok) = (%q, %v)", got, err)
	}
	if _, err := getURL(srv.URL + "/missing"); err == nil {
		t.Fatal("expected 404 error")
	}
}
