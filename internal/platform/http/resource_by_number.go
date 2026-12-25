package platformhttp

import (
	"context"
	"errors"
	"net/http"

	"supermetry/internal/platform/authz"
	coresites "supermetry/internal/sites"
)

// numbered describes a resource of a site that a URL names only by its number, such as
// /goals/12.
type numbered[T any] struct {
	name    string // for the answer "goal not found"
	param   string // the number's name in the route
	action  authz.Action
	roles   []authz.Role // empty when only the scope of the action counts
	ready   bool         // false when this server has no place to look the number up
	get     func(ctx context.Context, id int64) (resource T, siteID int32, err error)
	missing error // what get returns for a number that nothing has
}

// findNumbered returns the resource and its site if the principal may do the action
// there, and answers the request otherwise. Every route with such a number must use it.
// A refusal does not depend on whether the number exists: without the right it is 403 for
// every number, and with it 404 for each that is unknown or of a site out of reach.
func findNumbered[T any](h *handler, w http.ResponseWriter, r *http.Request, principal authz.Principal, resource numbered[T]) (coresites.Site, T, bool) {
	var none T
	notFound := func() (coresites.Site, T, bool) {
		writeProblem(w, http.StatusNotFound, "Not found", resource.name+" not found")
		return coresites.Site{}, none, false
	}
	if hasNoSites(principal) {
		return notFound()
	}
	if !allowedOnGrantedSites(w, principal, resource.action, resource.roles) {
		return coresites.Site{}, none, false
	}
	id, err := parseInt64(r.PathValue(resource.param))
	if err != nil || !resource.ready {
		return notFound()
	}
	found, siteID, err := resource.get(r.Context(), id)
	if errors.Is(err, resource.missing) {
		return notFound()
	}
	if err != nil {
		serviceError(w, err)
		return coresites.Site{}, none, false
	}
	site, visible := h.findVisibleSite(principal, siteID)
	if !visible || !authz.Can(principal, resource.action, siteID) {
		return notFound()
	}
	return site, found, true
}

// hasNoSites reports whether the principal is limited to an empty list of sites.
func hasNoSites(principal authz.Principal) bool {
	return principal.SiteIDs != nil && len(principal.SiteIDs) == 0
}

// allowedOnGrantedSites answers 403 if the principal does not have one of the roles,
// or the scope for the action; without roles, only the scope counts. Call it before the
// lookup of a number, so that this is the answer for every number.
func allowedOnGrantedSites(w http.ResponseWriter, principal authz.Principal, action authz.Action, roles []authz.Role) bool {
	if (len(roles) == 0 || roleAllowed(principal.Role, roles)) && authz.CanOnGrantedSites(principal, action) {
		return true
	}
	writeProblem(w, http.StatusForbidden, "Forbidden", "the principal cannot perform this action")
	return false
}
