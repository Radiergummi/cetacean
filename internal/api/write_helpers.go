package api

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/swarm"
	json "github.com/goccy/go-json"

	"github.com/radiergummi/cetacean/internal/acl"
	"github.com/radiergummi/cetacean/internal/api/problem"
	"github.com/radiergummi/cetacean/internal/api/sse"
	"github.com/radiergummi/cetacean/internal/auth"
	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/cluster"
)

// lookupOr404 resolves a resource from the cache by key. Returns false (and
// writes a 404 error response) if the resource is not found. The error code
// is looked up from notFoundCodes by resource name.
func lookupOr404[T any](
	w http.ResponseWriter,
	r *http.Request,
	resource string,
	key string,
	getter func(string) (T, bool),
) (T, bool) {
	item, ok := getter(key)
	if !ok {
		code := notFoundCodes[resource]
		problem.Write(w, r, code, fmt.Sprintf("%s %q not found", resource, key))
	}
	return item, ok
}

// lookupACL resolves a resource by key, checks the read ACL, and returns it.
// Returns false (and writes the error response) if not found or denied.
func lookupACL[T any](
	h *Handlers,
	w http.ResponseWriter,
	r *http.Request,
	resource string,
	key string,
	getter func(string) (T, bool),
	aclResource func(T) string,
) (T, bool) {
	item, ok := lookupOr404(w, r, resource, key, getter)
	if !ok {
		return item, false
	}

	if !h.acl.Can(auth.IdentityFromContext(r.Context()), "read", aclResource(item)) {
		problem.Write(w, r, "ACL001", "access denied")
		var zero T
		return zero, false
	}

	return item, true
}

// filterServiceRefs applies ACL read filtering to a list of service
// cross-references. Used by detail handlers that include "used by" services.
// Always returns a non-nil slice so the field serializes as [] instead of null.
func (h *Handlers) filterServiceRefs(r *http.Request, refs []cache.ServiceRef) []cache.ServiceRef {
	filtered := acl.Filter(
		h.acl,
		auth.IdentityFromContext(r.Context()),
		"read",
		refs,
		cluster.ServiceRefACLResource,
	)
	if filtered == nil {
		return []cache.ServiceRef{}
	}
	return filtered
}

var notFoundCodes = map[string]string{
	"service": "SVC003",
	"node":    "NOD003",
	"task":    "TSK002",
	"volume":  "VOL002",
	"network": "NET002",
	"config":  "CFG002",
	"secret":  "SEC002",
	"plugin":  "PLG004",
	"stack":   "STK001",
}

// invalidCodes are the problem codes of the domain rules a use case refuses
// a write by; any other invalid write is the engine's.
var invalidCodes = map[error]string{
	cluster.ErrScaleGlobal:    "SVC005",
	cluster.ErrNoPreviousSpec: "SVC007",
	cluster.ErrImageRequired:  "SVC006",
}

// maxWriteBody caps every write request body.
const maxWriteBody = 1 << 20

func limitWriteBody(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxWriteBody)
}

// decodeJSON reads and decodes a JSON request body into T, enforcing the body
// limit. Returns the decoded value and true on success. On failure, it writes
// an API006 error response and returns the zero value and false.
func decodeJSON[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	return decodeBody[T](w, r, "API006", "invalid request body")
}

// decodeMergePatch is decodeJSON for a merge-patch body, which answers a
// decode failure with API008. The caller checks the Content-Type itself.
func decodeMergePatch[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	return decodeBody[T](w, r, "API008", "invalid JSON")
}

// decodeListMergePatch reads a merge patch whose one member replaces a list.
// present is false when the member is absent, which RFC 7396 reads as no
// change; null and [] both clear the list. Any other member is refused, since
// names match exactly and a misspelt one would otherwise change nothing.
func decodeListMergePatch[T any](
	w http.ResponseWriter,
	r *http.Request,
	member string,
) (list []T, present, ok bool) {
	patch, ok := decodeMergePatch[map[string]json.RawMessage](w, r)
	if !ok {
		return nil, false, false
	}
	if patch == nil {
		problem.Write(w, r, "API008", "the merge patch must be a JSON object")
		return nil, false, false
	}

	for name := range patch {
		if name != member {
			problem.Write(w, r, "API008", fmt.Sprintf(
				"unknown member %q: this merge patch takes only %q", name, member,
			))
			return nil, false, false
		}
	}

	raw, present := patch[member]
	if !present {
		return nil, false, true
	}

	if err := json.Unmarshal(raw, &list); err != nil {
		problem.Write(w, r, "API008", "invalid JSON")
		return nil, false, false
	}

	return list, true, true
}

func decodeBody[T any](w http.ResponseWriter, r *http.Request, code, message string) (T, bool) {
	limitWriteBody(w, r)

	var v T
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		problem.Write(w, r, code, message)
		return v, false
	}

	return v, true
}

// writeDockerError is writeResourceError for a write with no conflict code,
// whose conflicts answer as engine failures.
func writeDockerError(
	w http.ResponseWriter,
	r *http.Request,
	err error,
	resource string,
	id string,
) {
	writeResourceError(w, r, err, resource, id, "")
}

// writeResourceError maps a refused write through cluster.ClassifyWrite,
// answering a conflict with conflictCode, or with 412 when the version was the
// one an If-Match precondition validated.
func writeResourceError(
	w http.ResponseWriter,
	r *http.Request,
	err error,
	resource, id, conflictCode string,
) {
	refusal, ok := cluster.ClassifyWrite(err, resource, id)
	if !ok {
		refusal = &cluster.WriteError{Kind: cluster.Engine, Resource: resource, Err: err}
	}

	writeRefusal(w, r, refusal, conflictCode)
}

// writeRefusal answers a classified refusal with its problem code; a conflict
// without a conflictCode is an engine failure.
func writeRefusal(
	w http.ResponseWriter,
	r *http.Request,
	refusal *cluster.WriteError,
	conflictCode string,
) {
	switch refusal.Kind {
	case cluster.NotFound:
		logWithheld(r, refusal)
		if code, ok := notFoundCodes[refusal.Resource]; ok {
			problem.Write(w, r, code, refusal.Detail)
		} else {
			problem.WriteStatus(w, r, http.StatusNotFound, refusal.Detail)
		}
		return
	case cluster.Denied:
		code := "ACL002"
		if _, ok := errors.AsType[*cluster.AttachDeniedError](refusal.Err); ok {
			code = "ACL001"
		}
		problem.Write(w, r, code, refusal.Detail)
		return
	case cluster.BelowTier, cluster.HostAccess:
		problem.Write(w, r, "OPS001", refusal.Detail)
		return
	case cluster.Invalid:
		code := "ENG003"
		for rule, ruleCode := range invalidCodes {
			if errors.Is(refusal.Err, rule) {
				code = ruleCode
			}
		}
		problem.Write(w, r, code, refusal.Detail)
		return
	case cluster.Unavailable:
		problem.Write(w, r, "ENG001", refusal.Detail)
		return
	case cluster.Stale:
		if preconditioned(r.Context()) {
			problem.Write(w, r, "API013",
				"If-Match did not match the current state of the resource")
			return
		}
		fallthrough
	case cluster.Conflict:
		if conflictCode != "" {
			logWithheld(r, refusal)
			problem.Write(w, r, conflictCode, refusal.Detail)
			return
		}
	case cluster.Engine:
	}

	slog.ErrorContext(r.Context(), "failed to update "+refusal.Resource, "error", refusal.Err)
	problem.Write(w, r, "ENG004", "failed to update "+refusal.Resource)
}

func logWithheld(r *http.Request, refusal *cluster.WriteError) {
	if refusal.Withheld() {
		slog.InfoContext(
			r.Context(),
			"write refused",
			"resource",
			refusal.Resource,
			"error",
			refusal.Err,
		)
	}
}

// writeMutation calls a writer function and writes the standard detail
// response. It handles error mapping via writeResourceError and JSON-LD
// wrapping via the resp callback.
func writeMutation[T any](
	w http.ResponseWriter,
	r *http.Request,
	resource, id, conflictCode string,
	resp func(T) DetailResponse,
	fn func() (T, error),
) {
	updated, err := fn()
	if err != nil {
		writeResourceError(w, r, err, resource, id, conflictCode)
		return
	}
	writeMutationResponse(w, r, resp(updated))
}

// writeServiceMutation calls a service writer and writes the standard detail
// response, honouring the RFC 7240 wait and respond-async preferences. It
// spells out what writeMutation does because the preference handling sits
// between the write and the response, and an expired wait answers 202.
func (h *Handlers) writeServiceMutation(
	w http.ResponseWriter,
	r *http.Request,
	id string,
	fn func() (swarm.Service, error),
) {
	svc, err := fn()
	if err != nil {
		writeResourceError(w, r, err, "service", id, "SVC001")
		return
	}

	svc, handled := h.awaitPreferred(w, r, id, svc)
	if handled {
		return
	}

	writeMutationResponse(w, r, NewDetailResponse(
		r.Context(), "/services/"+id, "Service", ServiceResponse{Service: svc},
	))
}

// awaitPreferred applies the RFC 7240 wait and respond-async preferences to an
// accepted mutation, returning the service to render and whether it answered
// itself. The version to converge to comes from the write, not the
// asynchronously filled cache; the request context passes through.
func (h *Handlers) awaitPreferred(
	w http.ResponseWriter,
	r *http.Request,
	id string,
	svc swarm.Service,
) (swarm.Service, bool) {
	// id addresses the response, matching how the 200 identifies itself;
	// svc.ID addresses the cache, which is keyed by ID alone.
	wait, wanted := preferWait(r)
	async := preferRespondAsync(r)

	if !wanted && !async {
		return svc, false
	}

	var (
		progress string
		err      error
	)

	// At the cap the write is answered as respond-async would answer it: the
	// change was accepted, and the client polls instead of holding a slot.
	waiting := wanted && tryAcquire(&h.activePreferWaits, maxPreferWaits)
	if wanted && !waiting {
		w.Header().Set("Retry-After", sse.RetryAfter())
		wanted = false
	}

	if waiting {
		func() {
			defer h.activePreferWaits.Add(-1)
			progress, err = cluster.AwaitService(
				r.Context(), h.cache, svc.ID, svc.Version.Index,
				cluster.ConvergencePollInterval, wait,
			)
		}()
	}

	// RFC 7240 §2 asks for the wait actually applied, which preferWait may
	// have clamped to the server ceiling, not for the one requested.
	if wanted && !async && err == nil {
		applyPreference(
			w,
			"wait="+strconv.FormatInt(int64(wait/time.Second), 10),
		)

		// The service Docker returned describes the moment it accepted the
		// write — the state the wait existed to move past. AwaitService only
		// succeeds once the cache holds that version or beyond, so the cached
		// copy is the settled one, unless it has since been removed.
		if settled, ok := h.cache.GetService(svc.ID); ok {
			return settled, false
		}

		return svc, false
	}

	// RFC 7240 §4.1 asks only for somewhere to obtain status: the service's own
	// UpdateStatus reports convergence, with a per-resource SSE stream beside it.
	w.Header().Set("Location", absPath(r.Context(), "/services/"+id))

	if async {
		applyPreference(w, "respond-async")
	}

	// writeJSONStatus, not writeCachedJSONStatus: an ETag here would invite a
	// 304 on a write that did happen.
	writeJSONStatus(w, http.StatusAccepted, NewDetailResponse(
		r.Context(), "/services/"+id, "Service", AcceptedServiceResponse{
			Service:  svc,
			Progress: progress,
		},
	))

	return svc, true
}

// writeNodeMutation calls a node writer function and writes the standard
// node detail response.
func writeNodeMutation(
	w http.ResponseWriter,
	r *http.Request,
	id string,
	fn func() (swarm.Node, error),
) {
	writeMutation(w, r, "node", id, "NOD002", func(node swarm.Node) DetailResponse {
		return NewDetailResponse(r.Context(), "/nodes/"+id, "Node", NodeResponse{
			Node: node,
		})
	}, fn)
}

// specPatchError is a refusal raised inside a service-spec mutator, carrying
// the code to answer with. The mutator runs inside the writer (see
// structMergePatch), so the handler sees only an error and has to be able to
// tell one of these from a Docker failure.
type specPatchError struct {
	code    string
	message string
}

func (e *specPatchError) Error() string { return e.message }

// errNoContainerSpec is what a mutator reaching for a service's container spec
// raises when there is none, matching the code the writers answered with when
// they made that check themselves.
var errNoContainerSpec = &specPatchError{"ENG003", "service has no container spec"}

// structMergePatch reads a merge-patch body and returns a function merging it
// into a current value, unmarshalling into target; false means the request was
// unusable and the error is written. Parsing and applying are separate so the
// merge runs inside the writer, against the spec the engine currently holds.
func structMergePatch(
	w http.ResponseWriter,
	r *http.Request,
	errCode string,
	errMsg string,
) (func(current, target any) error, bool) {
	limitWriteBody(w, r)

	if !requireMergePatch(w, r) {
		return nil, false
	}

	patchBytes, err := io.ReadAll(r.Body)
	if err != nil {
		problem.Write(w, r, "API007", "failed to read request body")
		return nil, false
	}

	var patchMap map[string]any
	if err := json.Unmarshal(patchBytes, &patchMap); err != nil {
		problem.Write(w, r, "API008", "invalid JSON")
		return nil, false
	}

	return func(current, target any) error {
		base, err := json.Marshal(current)
		if err != nil {
			return &specPatchError{"API009", "failed to marshal current state"}
		}

		var baseMap map[string]any
		if err := json.Unmarshal(base, &baseMap); err != nil {
			return &specPatchError{"API009", "failed to unmarshal current state"}
		}

		mergePatch(baseMap, patchMap)

		merged, err := json.Marshal(baseMap)
		if err != nil {
			return &specPatchError{"API009", "failed to marshal merged state"}
		}

		if err := json.Unmarshal(merged, target); err != nil {
			return &specPatchError{errCode, errMsg}
		}

		return nil
	}, true
}

// writeServiceSectionError answers a refused service section write: a
// specPatchError or a patch that did not apply is the request's own fault,
// anything else is mapped as the write's refusal.
func writeServiceSectionError(
	w http.ResponseWriter,
	r *http.Request,
	id string,
	err error,
) {
	if spe, ok := errors.AsType[*specPatchError](err); ok {
		problem.Write(w, r, spe.code, spe.message)
		return
	}
	if isPatchApplyError(err) {
		writePatchError(w, r, err)
		return
	}

	writeResourceError(w, r, err, "service", id, "SVC001")
}

// requireMergePatch validates Content-Type is application/merge-patch+json.
// Returns false and writes a 415 error response if not satisfied.
func requireMergePatch(w http.ResponseWriter, r *http.Request) bool {
	if requestMediaType(r) != "application/merge-patch+json" {
		refuseMediaType(w, r, AcceptMergePatch)
		return false
	}
	return true
}

// refuseMediaType answers 415 for a body whose type is none of accepted.
func refuseMediaType(w http.ResponseWriter, r *http.Request, accepted ...string) {
	if r.Method == http.MethodPatch {
		w.Header().Set("Accept-Patch", strings.Join(accepted, ", "))
	}
	problem.Write(w, r, "API004", "Content-Type must be "+strings.Join(accepted, " or "))
}

// requestMediaType is the request's Content-Type without parameters, lowered
// as RFC 9110 §8.3.1 compares it, or "" when the field does not parse.
func requestMediaType(r *http.Request) string {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return ""
	}

	return mediaType
}

// parsePatchMutator validates Content-Type, reads the body and returns a
// MapMutator applying the JSON Patch or Merge Patch to whatever map the writer
// hands it, against a live inspect — pre-merging against the cache would drop
// concurrent changes. Request failures are written to w; patch failures bubble up.
func parsePatchMutator(
	w http.ResponseWriter,
	r *http.Request,
) (func(map[string]string) (map[string]string, error), bool) {
	limitWriteBody(w, r)

	ct := requestMediaType(r)
	isJSONPatch := ct == "application/json-patch+json"
	isMergePatch := ct == "application/merge-patch+json"

	if !isJSONPatch && !isMergePatch {
		refuseMediaType(w, r, "application/json-patch+json", AcceptMergePatch)
		return nil, false
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		problem.Write(w, r, "API007", "failed to read request body")
		return nil, false
	}

	if isJSONPatch {
		var ops []PatchOp
		if err := json.Unmarshal(body, &ops); err != nil {
			problem.Write(w, r, "API006", "invalid request body")
			return nil, false
		}
		return func(current map[string]string) (map[string]string, error) {
			if current == nil {
				current = map[string]string{}
			}
			return applyJSONPatch(current, ops)
		}, true
	}

	// Merge Patch (RFC 7396): unmarshal the patch document upfront so invalid
	// JSON surfaces as a 400 before the writer even runs an inspect.
	var mergePatch map[string]*string
	if err := json.Unmarshal(body, &mergePatch); err != nil {
		problem.Write(w, r, "API006", "invalid request body")
		return nil, false
	}
	return func(current map[string]string) (map[string]string, error) {
		out := make(map[string]string, len(current)+len(mergePatch))
		maps.Copy(out, current)
		for k, v := range mergePatch {
			if v == nil {
				delete(out, k)
				continue
			}
			out[k] = *v
		}
		return out, nil
	}, true
}

// isPatchApplyError reports whether err originated from patch application
// inside the writer-side mutator. These errors map to 400/409 rather than
// the writer's usual 500 / SVC001 / NODE001 codes.
func isPatchApplyError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := errors.AsType[*testFailedError](err); ok {
		return true
	}
	return errors.Is(err, errPatchApply)
}

// writePatchError maps JSON Patch application errors to error codes.
func writePatchError(w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := errors.AsType[*testFailedError](err); ok {
		problem.Write(w, r, "API010", err.Error())
		return
	}
	problem.Write(w, r, "API011", err.Error())
}

type updateImageRequest struct {
	Image string `json:"image"`
}

type scaleRequest struct {
	Replicas *uint64 `json:"replicas"`
}

type serviceConfigRef struct {
	ConfigID   string `json:"configID"`
	ConfigName string `json:"configName"`
	FileName   string `json:"fileName"`
}

type serviceSecretRef struct {
	SecretID   string `json:"secretID"`
	SecretName string `json:"secretName"`
	FileName   string `json:"fileName"`
}

type serviceNetworkRef struct {
	Target  string   `json:"target"`
	Aliases []string `json:"aliases,omitempty"`
}

type createResourceRequest struct {
	Name string `json:"name"`
	Data string `json:"data"`

	// Elicitation names the secret entry an MCP caller left for this person.
	Elicitation string `json:"elicitation,omitempty"`
}
