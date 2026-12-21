// Command observer exposes only the Docker reads required for the live
// inventory. Run on a private network with no published port.
package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"time"
)

var inventory = regexp.MustCompile(
	`^/(v[0-9]+\.[0-9]+/)?(_ping|version|events|(nodes|services|tasks|configs|secrets|networks|volumes)(/[a-zA-Z0-9_][a-zA-Z0-9_.-]*)?)$`,
)

func observer(transport http.RoundTripper) http.Handler {
	upstream := &url.URL{Scheme: "http", Host: "docker"}
	proxy := &httputil.ReverseProxy{
		Transport: transport, FlushInterval: -1,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream)
			r.Out.Header = make(http.Header)
			r.Out.Body = nil
			r.Out.ContentLength = 0
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
			!inventory.MatchString(r.URL.EscapedPath()) ||
			r.Header.Get("Upgrade") != "" ||
			r.ContentLength != 0 {
			http.Error(w, "outside observer policy", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

func main() {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", "/var/run/docker.sock")
		},
		ResponseHeaderTimeout: 2 * time.Minute,
	}
	server := http.Server{
		Addr:              ":2375",
		Handler:           observer(transport),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       time.Minute,
	}
	log.Fatal(server.ListenAndServe())
}
