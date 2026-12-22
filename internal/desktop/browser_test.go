package desktop

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type browserRoundTrip func(*http.Request) (*http.Response, error)

func (f browserRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBrowserControlRequiresDesktopSession(t *testing.T) {
	for _, tc := range []struct {
		name, origin, cookie string
		verified, want       int
	}{
		{"no session", browserOrigin, "", 200, 401},
		{"expired", browserOrigin, "expired", 401, 401},
		{"unavailable", browserOrigin, "test", 503, 503},
		{"foreign", "https://other.example", "test", 200, 403},
		{"authorized", browserOrigin, "test", 200, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			verify := browserRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != browserOrigin+"/desk-api/healthz" || r.Header.Get("Cookie") != "aoe_sess="+tc.cookie || r.Body != nil {
					t.Fatal("unexpected authentication request")
				}
				return &http.Response{StatusCode: tc.verified, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})
			control := browserRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.URL.Path != "/desktop" {
					t.Fatal("credentials or wrong endpoint forwarded")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})
			req := httptest.NewRequest("POST", browserOrigin+"/desk-api/browser/control", strings.NewReader(`{"op":"list"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Desk-Request", "1")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Authorization", "not-for-browser")
			req.AddCookie(&http.Cookie{Name: "extra", Value: "unrelated"})
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: "aoe_sess", Value: tc.cookie})
			}
			rec := httptest.NewRecorder()
			browserControl(verify, control)(rec, req)
			if rec.Code != tc.want || (calls == 1) != (tc.want == 200) || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status %d, forwarded %d", rec.Code, calls)
			}
		})
	}
}

func TestBrowserStream(t *testing.T) {
	data := strings.Repeat("x", 8<<20+1)
	for _, code := range []int{401, 200} {
		verify := browserRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Cookie") != "aoe_sess=test" {
				t.Fatal("missing verifier cookie")
			}
			return &http.Response{StatusCode: code, Body: http.NoBody}, nil
		})
		control := browserRoundTrip(func(r *http.Request) (*http.Response, error) {
			if code != 200 || r.URL.Path != "/stream" || r.Header.Get("Cookie") != "" {
				t.Fatal("unexpected stream request")
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/octet-stream"}}, Body: io.NopCloser(strings.NewReader(data))}, nil
		})
		req := httptest.NewRequest("POST", browserOrigin+"/desk-api/browser/stream", strings.NewReader("{}"))
		req.Header.Set("Origin", browserOrigin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("X-Desk-Request", "1")
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "aoe_sess", Value: "test"})
		rec := httptest.NewRecorder()
		browserControl(verify, control)(rec, req)
		if rec.Code != code || (code == 200 && (!rec.Flushed || rec.Body.String() != data || rec.Header().Get("Content-Type") != "application/octet-stream")) {
			t.Fatalf("status %d, flushed %t, length %d", rec.Code, rec.Flushed, rec.Body.Len())
		}
	}
}
