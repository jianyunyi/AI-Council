package council

import (
	"net/http"

	"github.com/zeromicro/go-zero/rest/pathvar"

	"github.com/aicouncil/aicouncil/internal/app/group"
)

func costWindowFrom(r *http.Request) group.CostWindowInput {
	q := r.URL.Query()
	return group.CostWindowInput{From: q.Get("from"), To: q.Get("to")}
}

func (a *API) getGroupCosts(w http.ResponseWriter, r *http.Request) {
	out, err := a.groups.GroupCosts(r.Context(), a.groupActor(r), pathvar.Vars(r)["id"], costWindowFrom(r))
	if err != nil {
		a.groupFail(w, err)
		return
	}
	a.groupOK(w, http.StatusOK, out)
}

func (a *API) listGroupCosts(w http.ResponseWriter, r *http.Request) {
	if !a.hasCouncilPermission(r, PermGroupReadAny) { // C6
		writeErr(w, http.StatusForbidden, "forbidden", "missing permission "+PermGroupReadAny)
		return
	}
	limit, err1 := queryInt64(r, "limit")
	offset, err2 := queryInt64(r, "offset")
	if err1 != nil || err2 != nil {
		a.groupBadRequest(w, "invalid limit/offset")
		return
	}
	out, err := a.groups.ListGroupCosts(r.Context(), a.groupActor(r), costWindowFrom(r), int(limit), int(offset))
	if err != nil {
		a.groupFail(w, err)
		return
	}
	a.groupOK(w, http.StatusOK, out)
}
