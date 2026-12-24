package httpapi_test

import (
	"crypto/rand"
	"net/http"
	"strings"
	"testing"
)

// Only a dedicated, single-job capability is valid for the bridge.
// Even a valid account token must not be silently accepted as a tab.
func TestBrowserNoAmbientAuthorization(t *testing.T) {
	x := newSite(t)
	ext := "chrome-extension://" + strings.Repeat("b", 32)
	for _, tc := range []struct {
		origin, authorization, body string
		want                        int
	}{
		{"", "KeaTab " + x.token, "{}", 403},
		{"https://app.example", "KeaTab " + x.token, "{}", 403},
		{ext + "/", "KeaTab " + x.token, "{}", 403},
		{ext, "Bearer " + x.token, "{}", 403},
		{ext, "KeaTab " + x.token, `{"site":"local-tab"}`, 403},
		{ext, "KeaTab " + rand.Text(), `{"site":"local-tab","script":"bad"}`, 400},
		{ext, "KeaTab " + rand.Text(), `{"site":"local-tab","site":"second.example"}`, 400},
	} {
		req, err := http.NewRequestWithContext(t.Context(), "POST", x.srv.URL+"/v1/browser/connect", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", tc.authorization)
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Content-Type", "application/json")
		res, err := x.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if v := check(t, res, tc.want); strings.Contains(v, tc.authorization) || res.Header.Get("Access-Control-Allow-Origin") != "" || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("unsafe bridge response")
		}
	}
}
