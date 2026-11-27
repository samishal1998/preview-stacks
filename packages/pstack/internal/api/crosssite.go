package api

import (
	"net/http"
	"net/url"
	"strings"
)

// crossSite reports a request a page on another origin had a browser send. A browser attaches the
// session cookie to it, and every preview on *.<domain> is same-site with the console, so
// SameSite=Lax does not stop it; with no token configured there is no credential to withhold at all.
// Handle refuses it after the gate, for every route below.
//
// Checked only where a page can cause an effect without reading the answer: an unsafe method, and
// a WebSocket upgrade, which is a GET. A request carrying a bearer is exempt: a page cannot set
// Authorization on another origin without a preflight this API never answers, and never on a
// WebSocket.
//
// Sec-Fetch-Site decides when present. Browsers send it only to a secure origin or localhost, so
// without it Origin decides, and its host and port must be the request's Host: the name the page
// was loaded from, whichever of the host's domains that is. A request with neither header is not a
// browser's: the CLI, CI, the SDK and curl send neither.
func crossSite(r *http.Request) bool {
	if bearer(r) != "" {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		if !isUpgrade(r) {
			return false
		}
	}
	if site := r.Header.Get("sec-fetch-site"); site != "" {
		return site != "same-origin" && site != "none"
	}
	origin := r.Header.Get("origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	return err != nil || !strings.EqualFold(u.Host, r.Host)
}
