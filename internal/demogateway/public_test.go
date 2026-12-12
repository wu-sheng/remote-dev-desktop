package demogateway

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestEntryNeedsHAProxysSignIn: on the site's host nothing is looked up without the
// verified mark, and on a demo's host the mark counts for nothing.
func TestEntryNeedsHAProxysSignIn(t *testing.T) {
	g, fp, _ := newTestGateway(t)
	fp.up(4000, 1)
	d := register(t, g, "app", 4000, sessA, "/w/a")
	entry := "/demo/app/" + d.ID

	for _, hdr := range [][]string{nil, {VerifiedHeader, "true"}, {VerifiedHeader, "1", VerifiedHeader, "1"}, {VerifiedHeader, ""}} {
		rec := public(g, "GET", testSite, entry, hdr...)
		must(t, rec.Code == http.StatusForbidden && rec.Header().Get("Location") == "", "unverified %v: %d", hdr, rec.Code)
		rec = public(g, "GET", testSite, "/demo/nosuch/"+d.ID, hdr...)
		must(t, rec.Code == http.StatusForbidden, "unverified, unknown demo %v: %d, want the same 403", hdr, rec.Code)
	}
	must(t, public(g, "POST", testSite, entry, VerifiedHeader, "1").Code == http.StatusMethodNotAllowed, "POST to the entry")
	must(t, public(g, "GET", strings.ToUpper(testSite), entry, VerifiedHeader, "1").Code == http.StatusSeeOther, "host case matters")
	must(t, public(g, "GET", testSite+":8443", entry, VerifiedHeader, "1").Code == http.StatusMisdirectedRequest, "host with another port accepted")
	must(t, public(g, "GET", "evil.example", entry, VerifiedHeader, "1").Code == http.StatusMisdirectedRequest, "another host accepted")
	must(t, public(g, "GET", "x."+d.ID+".demo."+testSite, "/", VerifiedHeader, "1").Code == http.StatusMisdirectedRequest, "nested demo host")

	// The demo's host ignores the mark: no grant, no proxying.
	rec := public(g, "GET", demoHost(d.ID), "/", VerifiedHeader, "1")
	must(t, rec.Code == http.StatusUnauthorized, "verified header on a demo host: %d", rec.Code)
	rec = public(g, "GET", demoHost(d.ID), "/demo/app/"+d.ID, VerifiedHeader, "1", "Accept", "text/html")
	must(t, rec.Code == http.StatusSeeOther && strings.HasPrefix(rec.Header().Get("Location"), "https://"+testSite+"/demo/app/"+d.ID),
		"entry path on a demo host: %d %s", rec.Code, rec.Header().Get("Location"))

	// Health for HAProxy's loopback probes only; the control API is not on this listener.
	for _, host := range []string{"", "127.0.0.1:8091", "localhost:8091", "[::1]:8091"} {
		must(t, public(g, "GET", host, "/healthz").Code == http.StatusOK, "healthz on %q", host)
		must(t, public(g, "GET", host, "/demos").Code == http.StatusNotFound, "control API on the public listener via %q", host)
	}
	must(t, public(g, "GET", testSite, "/healthz", VerifiedHeader, "1").Code == http.StatusNotFound, "healthz on the site's host")
	must(t, public(g, "GET", demoHost(d.ID), "/healthz").Code == http.StatusUnauthorized, "healthz on a demo host skipped the session")
}

func TestGrantFlow(t *testing.T) {
	g, fp, clk := newTestGateway(t)
	fp.up(4000, 1)
	fp.up(4001, 2)
	a := register(t, g, "app", 4000, sessA, "/w/a")
	b := register(t, g, "other", 4001, sessA, "/w/a")

	rec := public(g, "GET", testSite, "/demo/app/"+a.ID+"?next="+url.QueryEscape("/page?x=1&y=%2F"), VerifiedHeader, "1")
	must(t, rec.Code == http.StatusSeeOther, "entry: %d", rec.Code)
	must(t, rec.Header().Get("Referrer-Policy") == "no-referrer" && rec.Header().Get("Cache-Control") == "no-store",
		"entry redirect headers: %v", rec.Header())
	loc, _ := url.Parse(rec.Header().Get("Location"))
	exchange := loc.RequestURI()
	must(t, loc.Host == demoHost(a.ID) && loc.Path == ExchangePath && len(loc.Query().Get("grant")) == 43, "grant redirect %s", loc)

	// A grant works on its own demo's host only, and once: shown elsewhere it is spent.
	rec = public(g, "GET", demoHost(b.ID), exchange)
	must(t, rec.Code == http.StatusForbidden && rec.Header().Get("Location") == "" && len(rec.Result().Cookies()) == 0,
		"grant used on another demo's host: %d", rec.Code)
	rec = public(g, "GET", demoHost(a.ID), exchange)
	must(t, rec.Code == http.StatusForbidden, "grant still good after being shown to another host: %d", rec.Code)

	exchange = grantFor(t, g, a, "/page?x=1&y=%2F")
	rec = public(g, "POST", demoHost(a.ID), exchange)
	must(t, rec.Code == http.StatusMethodNotAllowed, "POST exchange: %d", rec.Code)
	rec = public(g, "GET", demoHost(a.ID), exchange)
	must(t, rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "https://"+demoHost(a.ID)+"/page?x=1&y=%2F",
		"exchange: %d %q", rec.Code, rec.Header().Get("Location"))
	var c *http.Cookie
	for _, k := range rec.Result().Cookies() {
		if k.Name == CookieName {
			c = k
		}
	}
	must(t, c != nil && c.Path == "/" && c.Domain == "" && c.Secure && c.HttpOnly && c.SameSite == http.SameSiteLaxMode && c.MaxAge == 900,
		"session cookie %+v", c)
	raw := rec.Header().Get("Set-Cookie")
	must(t, !strings.Contains(strings.ToLower(raw), "domain"), "session cookie has a Domain: %s", raw)

	// Used once: the same grant again gets a page, not a redirect (no loop), unless the
	// browser holds a session already.
	rec = public(g, "GET", demoHost(a.ID), exchange)
	must(t, rec.Code == http.StatusForbidden && rec.Header().Get("Location") == "", "grant reused: %d", rec.Code)
	must(t, strings.Contains(rec.Body.String(), "/demo/app/"+a.ID), "expired-link page has no way back")
	rec = public(g, "GET", demoHost(a.ID), exchange, "Cookie", cookieHeader(c.Value))
	must(t, rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "https://"+demoHost(a.ID)+"/", "stale link with a session: %d", rec.Code)

	// A grant lasts a minute.
	exchange = grantFor(t, g, a, "")
	clk.Add(61 * time.Second)
	must(t, public(g, "GET", demoHost(a.ID), exchange).Code == http.StatusForbidden, "expired grant accepted")

	// An offline demo gets no grant.
	fp.up(4001, 7)
	rec = public(g, "GET", testSite, "/demo/other/"+b.ID, VerifiedHeader, "1")
	must(t, rec.Code == http.StatusServiceUnavailable && rec.Header().Get("Location") == "", "offline demo: %d", rec.Code)
	// A name that does not match its id gets nothing either.
	must(t, public(g, "GET", testSite, "/demo/other/"+a.ID, VerifiedHeader, "1").Code == http.StatusNotFound, "id under another name")

	// Revoking spends its grants and ends its sessions.
	exchange = grantFor(t, g, a, "")
	must(t, control(g, "DELETE", "/demos/"+a.ID, "").Code == http.StatusNoContent, "delete")
	must(t, public(g, "GET", demoHost(a.ID), exchange).Code == http.StatusForbidden, "grant outlived its demo")
	must(t, public(g, "GET", demoHost(a.ID), "/", "Cookie", cookieHeader(c.Value)).Code == http.StatusNotFound, "session outlived its demo")
}

func TestEntryByNameOnly(t *testing.T) {
	g, fp, _ := newTestGateway(t)
	fp.up(4000, 1)
	fp.up(4001, 2)
	must(t, public(g, "GET", testSite, "/demo/app", VerifiedHeader, "1").Code == http.StatusNotFound, "no demo yet")

	a := register(t, g, "app", 4000, sessA, "/w/a")
	rec := public(g, "GET", testSite, "/demo/app/?next=%2Fx", VerifiedHeader, "1")
	must(t, rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "/demo/app/"+a.ID+"?next=%2Fx",
		"one demo: %d %q", rec.Code, rec.Header().Get("Location"))

	body := strings.Replace(regBody("app", 4001, sessB, "/w/b"), `"human"`, `"<b>Robot</b>"`, 1)
	must(t, control(g, "POST", "/demos", body).Code == http.StatusCreated, "second deployment")
	rec = public(g, "GET", testSite, "/demo/app", VerifiedHeader, "1")
	page := rec.Body.String()
	must(t, rec.Code == http.StatusOK && strings.Count(page, `href="/demo/app/`) == 2, "choices: %d %s", rec.Code, page)
	must(t, !strings.Contains(page, "<b>Robot") && strings.Contains(page, "&lt;b&gt;Robot"), "session name not escaped: %s", page)
	must(t, !strings.Contains(page, "/w/b"), "the page shows a full path: %s", page)
	csp := rec.Header().Get("Content-Security-Policy")
	must(t, strings.Contains(csp, "default-src 'none'") && !strings.Contains(csp, "unsafe-inline") && rec.Header().Get("X-Frame-Options") == "DENY",
		"page headers: %v", rec.Header())

	for _, bad := range []string{"/demo/", "/demo/App", "/demo/app/" + a.ID + "/x", "/demo/app/short", "/demo/app%2F" + a.ID, "/demos"} {
		must(t, public(g, "GET", testSite, bad, VerifiedHeader, "1").Code == http.StatusNotFound, "%s", bad)
	}
}

func TestDemoHostWithoutSession(t *testing.T) {
	g, fp, _ := newTestGateway(t)
	fp.up(4000, 1)
	d := register(t, g, "app", 4000, sessA, "/w/a")
	host := demoHost(d.ID)
	entry := "https://" + testSite + "/demo/app/" + d.ID

	// A page load goes back through the signed-in entry, keeping its path and query.
	rec := public(g, "GET", host, "/a/b%20c?q=1&r=%2F", "Sec-Fetch-Mode", "navigate", "Accept", "text/html")
	must(t, rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == entry+"?next="+url.QueryEscape("/a/b%20c?q=1&r=%2F"),
		"navigation: %d %q", rec.Code, rec.Header().Get("Location"))
	// ... and the entry hands it on to the exchange, which comes back to it.
	ex := grantFor(t, g, d, "/a/b%20c?q=1&r=%2F")
	rec = public(g, "GET", host, ex)
	must(t, rec.Header().Get("Location") == "https://"+host+"/a/b%20c?q=1&r=%2F", "round trip lost the path: %q", rec.Header().Get("Location"))
	// Only a path on the demo's host travels.
	for _, next := range []string{"//evil.example/", "/\\evil.example", "https://evil.example/", "/x#frag", ExchangePath + "?grant=x", "/a b"} {
		rec = public(g, "GET", host, grantFor(t, g, d, next))
		must(t, rec.Header().Get("Location") == "https://"+host+"/", "next %q led to %q", next, rec.Header().Get("Location"))
	}
	rec = public(g, "GET", host, "//evil.example/x", "Sec-Fetch-Mode", "navigate")
	must(t, rec.Header().Get("Location") == entry, "a //host path travelled: %q", rec.Header().Get("Location"))

	// Anything else gets a plain 401: no WWW-Authenticate (no browser prompt), no redirect.
	for _, hdr := range [][]string{
		{"Sec-Fetch-Mode", "cors", "Accept", "*/*"},
		{"Sec-Fetch-Mode", "no-cors", "Sec-Fetch-Dest", "script"},
		{"Sec-Fetch-Mode", "websocket", "Upgrade", "websocket", "Connection", "Upgrade"},
		{"Accept", "text/event-stream"},
	} {
		rec = public(g, "GET", host, "/api", hdr...)
		must(t, rec.Code == http.StatusUnauthorized && rec.Header().Get("WWW-Authenticate") == "" && rec.Header().Get("Location") == "",
			"%v: %d %v", hdr, rec.Code, rec.Header())
	}
	must(t, public(g, "POST", host, "/form", "Accept", "text/html").Code == http.StatusUnauthorized, "POST without a session")

	// A bad or foreign cookie counts as none.
	for _, ck := range []string{cookieHeader("junk"), cookieHeader(strings.Repeat("A", 43)), "rdd=" + strings.Repeat("A", 43)} {
		must(t, public(g, "GET", host, "/", "Cookie", ck).Code == http.StatusUnauthorized, "cookie %q let a request in", ck)
	}
	// The gateway's own paths are never the app's.
	must(t, public(g, "GET", host, ReservedPrefix+"other").Code == http.StatusNotFound, "reserved path proxied")
	must(t, public(g, "GET", demoHost("aaaaaaaaaaaaaaaa"), "/", "Sec-Fetch-Mode", "navigate").Code == http.StatusNotFound, "unknown demo")
}

func TestSessionLifetime(t *testing.T) {
	g, fp, clk := newTestGateway(t)
	fp.up(4000, 1)
	fp.up(4001, 2)
	a := register(t, g, "app", 4000, sessA, "/w/a")
	b := register(t, g, "other", 4001, sessA, "/w/a")
	cookie := signIn(t, g, a)
	host := demoHost(a.ID)

	// Bound to its host: no good on another demo's.
	must(t, public(g, "GET", demoHost(b.ID), "/", "Cookie", cookieHeader(cookie)).Code == http.StatusUnauthorized, "session crossed hosts")

	authorized := func() bool {
		req, _ := http.NewRequest("GET", "https://"+host+"/", nil)
		req.Header.Set("Cookie", cookieHeader(cookie))
		d, _ := g.authorize(req, a.ID)
		return d != nil
	}
	// 15 minutes from the exchange, however much it is used, and never sent again longer.
	for i := 1; i <= 15; i++ {
		clk.Add(time.Minute)
		must(t, authorized() == (i < 15), "after %d min: %v", i, !authorized())
	}
	// Then a page load goes back through the desktop's sign-in and returns, unseen; a
	// script's fetch or a frame gets a 401.
	rec := public(g, "GET", host, "/page?x=1", "Cookie", cookieHeader(cookie), "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document")
	must(t, rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "https://"+testSite+"/demo/app/"+a.ID+"?next=%2Fpage%3Fx%3D1",
		"expired page load: %d %q", rec.Code, rec.Header().Get("Location"))
	for _, hdr := range [][]string{{"Sec-Fetch-Mode", "cors"}, {"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "iframe", "Sec-Fetch-Site", "same-origin"}} {
		rec = public(g, "GET", host, "/page", append([]string{"Cookie", cookieHeader(cookie)}, hdr...)...)
		must(t, rec.Code == http.StatusUnauthorized, "expired %v: %d", hdr, rec.Code)
	}

	// Asked for longer, a session still lasts 15 minutes.
	g8, fp8, _ := newTestGateway(t, func(o *Options) { o.SessionMax = 8 * time.Hour })
	fp8.up(4000, 1)
	d := register(t, g8, "app", 4000, sessA, "/w/a")
	rec = public(g8, "GET", demoHost(d.ID), grantFor(t, g8, d, ""))
	must(t, len(rec.Result().Cookies()) == 1 && rec.Result().Cookies()[0].MaxAge == 900, "session cookie %v", rec.Result().Cookies())
}

// TestGrantsOnlyForTopLevelPageLoads: no other origin, same-site or not, can have a grant
// issued or spent through a script, a frame or a prefetch.
func TestGrantsOnlyForTopLevelPageLoads(t *testing.T) {
	g, fp, _ := newTestGateway(t)
	fp.up(4000, 1)
	d := register(t, g, "app", 4000, sessA, "/w/a")
	entry := "/demo/app/" + d.ID
	for _, hdr := range [][]string{
		{"Sec-Fetch-Mode", "cors", "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "empty"},
		{"Sec-Fetch-Mode", "no-cors", "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "image"},
		{"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "iframe"},
		{"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document", "Sec-Purpose", "prefetch"},
		{"Purpose", "prefetch"},
	} {
		rec := public(g, "GET", testSite, entry, append([]string{VerifiedHeader, "1"}, hdr...)...)
		must(t, rec.Code == http.StatusForbidden && rec.Header().Get("Location") == "", "entry %v: %d %q", hdr, rec.Code, rec.Header().Get("Location"))
	}
	must(t, len(g.grants) == 0, "grants issued: %d", len(g.grants))
	for _, site := range []string{"same-origin", "same-site", "cross-site", "none"} {
		rec := public(g, "GET", testSite, entry, VerifiedHeader, "1", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document", "Sec-Fetch-Site", site)
		must(t, rec.Code == http.StatusSeeOther, "page load from %s: %d", site, rec.Code)
	}

	// The exchange refuses anything but a page load, without spending the grant.
	ex := grantFor(t, g, d, "")
	rec := public(g, "GET", demoHost(d.ID), ex, "Sec-Fetch-Mode", "cors", "Sec-Fetch-Site", "same-site")
	must(t, rec.Code == http.StatusForbidden && len(rec.Result().Cookies()) == 0, "exchange from a script: %d", rec.Code)
	rec = public(g, "GET", demoHost(d.ID), ex, "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document", "Sec-Fetch-Site", "same-site")
	must(t, rec.Code == http.StatusSeeOther && len(rec.Result().Cookies()) == 1, "page load after a refused script: %d", rec.Code)
}
