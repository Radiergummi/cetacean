package api

import (
	"net/http"
	"slices"
	"strconv"
	"time"
)

// deprecatedSince is when filter and search gave way to query.
var deprecatedSince = time.Date(2026, time.December, 22, 0, 0, 0, 0, time.UTC)

const deprecationLink = "<" + documentationSite + `/api#deprecated-parameters>; ` +
	`rel="deprecation"; type="text/html"`

// markDeprecated tells a request using any of the deprecated parameters so
// (RFC 9745). No Sunset (RFC 8594) goes with it: no removal date is known.
func markDeprecated(w http.ResponseWriter, r *http.Request, parameters ...string) {
	if !slices.ContainsFunc(parameters, r.URL.Query().Has) {
		return
	}

	w.Header().Set("Deprecation", "@"+strconv.FormatInt(deprecatedSince.Unix(), 10))
	w.Header().Add("Link", deprecationLink)
}
