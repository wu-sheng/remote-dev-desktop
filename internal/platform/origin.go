package platform

import (
	"errors"
	"net"
	"net/http"
	"strings"
)

// CSRFHeader must be on every change the desktop page makes: another site's page cannot add it
// without a preflight, which nothing here answers.
const CSRFHeader = "X-Desk-Request"

// CheckOrigin lets a call through only from the desktop page itself. Every change needs
// CSRFHeader and an Origin that is exactly this site's (https and the Host HAProxy let through;
// plain http only on a loopback address), as for Published Sites. A read must not come from
// another site either, a demo's subdomain included: an Origin it sends must be this site's,
// and Sec-Fetch-Site, where the browser sends it, same-origin (or none, typed in by the user).
func CheckOrigin(r *http.Request) error {
	host := strings.ToLower(r.Host)
	if host == "" || strings.ContainsAny(host, "/@ \t\\") {
		return errors.New("refused: the request does not say where it is going")
	}
	origin := r.Header.Get("Origin")
	sameSite := func() bool { return origin == "https://"+host || loopback(host) && origin == "http://"+host }
	site := r.Header.Get("Sec-Fetch-Site")
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if origin != "" && !sameSite() {
			return errors.New("refused: the request comes from another site")
		}
		if site != "" && site != "same-origin" && site != "none" {
			return errors.New("refused: the request comes from another site")
		}
		return nil
	}
	if r.Header.Get(CSRFHeader) != "1" {
		return errors.New("refused: the request does not come from the desktop page")
	}
	if origin == "" {
		return errors.New("refused: the request does not say where it comes from")
	}
	if !sameSite() {
		return errors.New("refused: the request comes from another site")
	}
	if site != "" && site != "same-origin" {
		return errors.New("refused: the request comes from another site")
	}
	return nil
}

func loopback(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}
