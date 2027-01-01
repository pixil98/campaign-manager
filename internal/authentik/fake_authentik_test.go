package authentik_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/pixil98/campaign-manager/internal/authentik"
)

// fakePageSize is smaller than what the store asks for, so listing groups
// takes several pages.
const fakePageSize = 2

// The fields campaign-manager's permission check in authentik lets it send.
var (
	groupCreateFields = []string{"attributes", "name", "parents"}
	groupChangeFields = []string{"attributes", "name"}
	userChangeFields  = []string{"is_active"}
)

// fakeAuthentik serves the parts of authentik's API the store uses. It
// refuses requests campaign-manager's permission check would, and answers in
// the shape authentik's Go client decodes.
type fakeAuthentik struct {
	mu     sync.Mutex
	groups []*fakeGroup
	users  map[int32]*fakeUser
	nextPk int
}

type fakeGroup struct {
	pk         string
	name       string
	parents    []string
	attributes map[string]any
	users      []int32
}

type fakeUser struct {
	pk       int32
	username string
	name     string
	active   bool
	// service makes the account a service account, not a person's.
	service bool
	// refused makes changing the user fail, as authentik's permission check
	// does for accounts campaign-manager may not ban.
	refused bool
}

// newFakeAuthentik starts a fake with the base group and returns it with a
// Store that calls it.
func newFakeAuthentik(t *testing.T) (*fakeAuthentik, *authentik.Store) {
	t.Helper()
	f := &fakeAuthentik{users: make(map[int32]*fakeUser)}
	f.addGroup("campaigns", "", nil)
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	store, err := authentik.NewStore(srv.URL, srv.Client())
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	return f, store
}

// addGroup adds a group under the group named parent, if any, and returns
// its pk.
func (f *fakeAuthentik) addGroup(name, parent string, attributes map[string]any, users ...int32) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextPk++
	g := &fakeGroup{pk: fmt.Sprintf("group-%d", f.nextPk), name: name, attributes: attributes, users: users}
	if p := f.groupNamed(parent); p != nil {
		g.parents = []string{p.pk}
	}
	f.groups = append(f.groups, g)
	return g.pk
}

func (f *fakeAuthentik) addUser(pk int32, username, name string) *fakeUser {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := &fakeUser{pk: pk, username: username, name: name, active: true}
	f.users[pk] = u
	return u
}

// group returns a copy of the group named name, or nil.
func (f *fakeAuthentik) group(name string) *fakeGroup {
	f.mu.Lock()
	defer f.mu.Unlock()
	g := f.groupNamed(name)
	if g == nil {
		return nil
	}
	c := *g
	c.parents = slices.Clone(g.parents)
	c.attributes = roundTrip(g.attributes)
	c.users = slices.Sorted(slices.Values(g.users))
	return &c
}

// parentName returns the name of g's only parent.
func (f *fakeAuthentik) parentName(g *fakeGroup) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(g.parents) != 1 {
		return ""
	}
	if p := f.groupPk(g.parents[0]); p != nil {
		return p.name
	}
	return ""
}

func (f *fakeAuthentik) userActive(pk int32) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[pk].active
}

func (f *fakeAuthentik) groupNamed(name string) *fakeGroup {
	for _, g := range f.groups {
		if g.name == name {
			return g
		}
	}
	return nil
}

func (f *fakeAuthentik) groupPk(pk string) *fakeGroup {
	for _, g := range f.groups {
		if g.pk == pk {
			return g
		}
	}
	return nil
}

func (f *fakeAuthentik) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v3/core/groups/", f.listGroups)
	mux.HandleFunc("POST /api/v3/core/groups/", f.createGroup)
	mux.HandleFunc("GET /api/v3/core/groups/{pk}/", f.retrieveGroup)
	mux.HandleFunc("PATCH /api/v3/core/groups/{pk}/", f.patchGroup)
	mux.HandleFunc("POST /api/v3/core/groups/{pk}/add_user/", f.changeMembers(true))
	mux.HandleFunc("POST /api/v3/core/groups/{pk}/remove_user/", f.changeMembers(false))
	mux.HandleFunc("GET /api/v3/core/users/", f.listUsers)
	mux.HandleFunc("PATCH /api/v3/core/users/{pk}/", f.patchUser)
	return mux
}

func (f *fakeAuthentik) listGroups(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	matching := f.groups
	if name := r.URL.Query().Get("name"); name != "" {
		matching = slices.DeleteFunc(slices.Clone(f.groups), func(g *fakeGroup) bool { return g.name != name })
	}
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	start := min((page-1)*fakePageSize, len(matching))
	end := min(start+fakePageSize, len(matching))
	withUsers := r.URL.Query().Get("include_users") != "false"
	results := make([]map[string]any, 0, end-start)
	for _, g := range matching[start:end] {
		results = append(results, f.groupJSON(g, withUsers))
	}
	next := 0
	if end < len(matching) {
		next = page + 1
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pagination": map[string]any{
			"next": next, "previous": page - 1, "count": len(matching), "current": page,
			"total_pages": (len(matching) + fakePageSize - 1) / fakePageSize,
			"start_index": start + 1, "end_index": end,
		},
		"results":      results,
		"autocomplete": map[string]any{},
	})
}

func (f *fakeAuthentik) createGroup(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if !readJSON(w, r, &body, groupCreateFields) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var req struct {
		Name       string         `json:"name"`
		Parents    []string       `json:"parents"`
		Attributes map[string]any `json:"attributes"`
	}
	convert(body, &req)
	if len(req.Parents) != 1 || f.groupPk(req.Parents[0]) == nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "one parent that exists, please"})
		return
	}
	if f.groupNamed(req.Name) != nil {
		detail := map[string]any{"name": []string{"group with this name already exists."}}
		writeJSON(w, http.StatusBadRequest, detail)
		return
	}
	f.nextPk++
	g := &fakeGroup{
		pk: fmt.Sprintf("group-%d", f.nextPk), name: req.Name, parents: req.Parents, attributes: req.Attributes,
	}
	f.groups = append(f.groups, g)
	writeJSON(w, http.StatusCreated, f.groupJSON(g, true))
}

func (f *fakeAuthentik) retrieveGroup(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g := f.groupPk(r.PathValue("pk"))
	if g == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "No Group matches the given query."})
		return
	}
	writeJSON(w, http.StatusOK, f.groupJSON(g, r.URL.Query().Get("include_users") != "false"))
}

func (f *fakeAuthentik) patchGroup(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if !readJSON(w, r, &body, groupChangeFields) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g := f.groupPk(r.PathValue("pk"))
	if g == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "No Group matches the given query."})
		return
	}
	var req struct {
		Name       *string        `json:"name"`
		Attributes map[string]any `json:"attributes"`
	}
	convert(body, &req)
	if req.Name != nil {
		g.name = *req.Name
	}
	if req.Attributes != nil {
		g.attributes = req.Attributes
	}
	writeJSON(w, http.StatusOK, f.groupJSON(g, true))
}

func (f *fakeAuthentik) changeMembers(add bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Pk int32 `json:"pk"`
		}
		if !readJSON(w, r, &req, []string{"pk"}) {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		g := f.groupPk(r.PathValue("pk"))
		if g == nil || f.users[req.Pk] == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"detail": "Not found."})
			return
		}
		g.users = slices.DeleteFunc(g.users, func(u int32) bool { return u == req.Pk })
		if add {
			g.users = append(g.users, req.Pk)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakeAuthentik) patchUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IsActive *bool `json:"is_active"`
	}
	if !readJSON(w, r, &req, userChangeFields) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	pk, err := strconv.ParseInt(r.PathValue("pk"), 10, 32)
	u := f.users[int32(pk)]
	if err != nil || u == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "No User matches the given query."})
		return
	}
	if u.refused {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "campaign-manager may not change this account"})
		return
	}
	if req.IsActive != nil {
		u.active = *req.IsActive
	}
	writeJSON(w, http.StatusOK, userJSON(u))
}

// listUsers filters by username and type, and answers in one page.
func (f *fakeAuthentik) listUsers(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	types := r.URL.Query()["type"]
	results := []map[string]any{}
	for _, u := range f.users {
		kind := "internal"
		if u.service {
			kind = "service_account"
		}
		if u.username == r.URL.Query().Get("username") && (len(types) == 0 || slices.Contains(types, kind)) {
			results = append(results, userJSON(u))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pagination": map[string]any{
			"next": 0, "previous": 0, "count": len(results), "current": 1,
			"total_pages": 1, "start_index": 1, "end_index": len(results),
		},
		"results":      results,
		"autocomplete": map[string]any{},
	})
}

func userJSON(u *fakeUser) map[string]any {
	const date = "2027-01-01T00:00:00Z"
	return map[string]any{
		"pk": u.pk, "username": u.username, "name": u.name, "is_active": u.active,
		"date_joined": date, "is_superuser": false, "groups_obj": []any{}, "roles_obj": []any{},
		"avatar": "", "uid": u.username, "uuid": u.username, "password_change_date": date,
		"password_locked": false, "password_device": nil, "last_updated": date,
	}
}

func (f *fakeAuthentik) groupJSON(g *fakeGroup, withUsers bool) map[string]any {
	j := map[string]any{
		"pk": g.pk, "num_pk": 1, "name": g.name, "is_superuser": false,
		"parents": g.parents, "parents_obj": []any{}, "attributes": g.attributes,
		"users": g.users, "users_obj": nil, "roles": []string{}, "roles_obj": []any{},
		"inherited_roles_obj": nil, "children": []string{}, "children_obj": nil,
	}
	if withUsers {
		users := make([]map[string]any, 0, len(g.users))
		for _, pk := range g.users {
			u := f.users[pk]
			users = append(users, map[string]any{
				"pk": u.pk, "username": u.username, "name": u.name, "is_active": u.active, "uid": u.username,
			})
		}
		j["users_obj"] = users
	}
	return j
}

// readJSON decodes the request body into v, after refusing it with 403 if it
// has fields outside allowed, as campaign-manager's permission check does.
func readJSON(w http.ResponseWriter, r *http.Request, v any, allowed []string) bool {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return false
	}
	for field := range maps.Keys(body) {
		if !slices.Contains(allowed, field) {
			writeJSON(w, http.StatusForbidden, map[string]any{"detail": "campaign-manager may not set " + field})
			return false
		}
	}
	convert(body, v)
	return true
}

// convert decodes from, which came from JSON, into to.
func convert(from, to any) {
	// from was decoded from JSON, so it encodes.
	b, _ := json.Marshal(from)
	_ = json.Unmarshal(b, to)
}

// roundTrip returns a deep copy of attributes, in the types JSON decodes to.
func roundTrip(attributes map[string]any) map[string]any {
	var c map[string]any
	convert(attributes, &c)
	return c
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
