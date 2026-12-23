package api

import (
	"net/http"

	"github.com/radiergummi/cetacean/internal/cluster"
)

// HandleFilterIndex lists the fields ?query= may name on each resource list.
func HandleFilterIndex(w http.ResponseWriter, r *http.Request) {
	items := wrapItems(r.Context(), cluster.FieldCatalog(), "FilterFields",
		func(c cluster.CollectionFields) string { return "/api/filters#" + c.Collection })

	writeCachedJSON(w, r, NewCollectionResponse(r.Context(), items, len(items), len(items), 0))
}
