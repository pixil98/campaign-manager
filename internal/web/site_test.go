package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/pixil98/campaign-manager/internal/campaign"
)

const (
	fooId     campaign.Id = "foo"
	barId     campaign.Id = "bar"
	createdId campaign.Id = "test-new"
)

var (
	adminPerson   = person{username: "test-admin", caller: campaign.Caller{Admin: true}}
	officerPerson = person{username: "test-officer", caller: campaign.Caller{
		Permissions: map[campaign.Id][]campaign.Permission{
			fooId: {campaign.PermissionRead, campaign.PermissionWrite, campaign.PermissionManage},
			barId: {campaign.PermissionManage},
		},
	}}
	memberPerson = person{username: "test-member", caller: campaign.Caller{
		Permissions: map[campaign.Id][]campaign.Permission{
			fooId: {campaign.PermissionRead, campaign.PermissionWrite},
		},
	}}
)

// fakeCampaigns records what the site asks for. It checks no permissions:
// that's the service's job.
type fakeCampaigns struct {
	mu        sync.Mutex
	campaigns []campaign.Campaign
	members   []campaign.Member
	users     map[string]campaign.User
	// err, when set, is what every call returns.
	err   error
	calls []string
}

func newFakeCampaigns() *fakeCampaigns {
	return &fakeCampaigns{
		campaigns: []campaign.Campaign{
			{Id: barId, Name: "Bar", State: campaign.StateRetired},
			{Id: fooId, Name: "Foo", State: campaign.StateActive},
		},
		members: []campaign.Member{
			{User: campaign.User{Id: "101", Username: "test-officer", Name: "Test Officer"}, Role: campaign.RoleOfficer},
			{User: campaign.User{Id: "102", Username: "test-member", Name: "Test Member"}, Role: campaign.RoleMember},
		},
		users: map[string]campaign.User{
			"test-stranger": {Id: "103", Username: "test-stranger", Name: "Test Stranger"},
		},
	}
}

func (f *fakeCampaigns) record(format string, args ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
	return f.err
}

func (f *fakeCampaigns) Create(_ context.Context, _ campaign.Caller, name string) (campaign.Campaign, error) {
	if err := f.record("create %s", name); err != nil {
		return campaign.Campaign{}, err
	}
	return campaign.Campaign{Id: createdId, Name: name, State: campaign.StateActive}, nil
}

func (f *fakeCampaigns) Campaigns(_ context.Context, _ campaign.Caller) ([]campaign.Campaign, error) {
	if err := f.record("campaigns"); err != nil {
		return nil, err
	}
	return f.campaigns, nil
}

func (f *fakeCampaigns) Retire(_ context.Context, _ campaign.Caller, id campaign.Id) error {
	return f.record("retire %s", id)
}

func (f *fakeCampaigns) Members(_ context.Context, _ campaign.Caller, id campaign.Id) ([]campaign.Member, error) {
	if err := f.record("members %s", id); err != nil {
		return nil, err
	}
	return f.members, nil
}

func (f *fakeCampaigns) User(_ context.Context, _ campaign.Caller, username string) (campaign.User, error) {
	if err := f.record("user %s", username); err != nil {
		return campaign.User{}, err
	}
	u, ok := f.users[username]
	if !ok {
		return campaign.User{}, fmt.Errorf("looking up %q: %w", username, campaign.ErrNotFound)
	}
	return u, nil
}

func (f *fakeCampaigns) SetRole(
	_ context.Context, _ campaign.Caller, id campaign.Id, user campaign.UserId, r campaign.Role,
) error {
	return f.record("set-role %s %s %s", id, user, r)
}

func (f *fakeCampaigns) RemoveMember(_ context.Context, _ campaign.Caller, id campaign.Id, user campaign.UserId) error {
	return f.record("remove %s %s", id, user)
}

func (f *fakeCampaigns) Ban(_ context.Context, _ campaign.Caller, user campaign.UserId) error {
	return f.record("ban %s", user)
}

// fakeAuth says every request is from who, or from no one if who is nil.
type fakeAuth struct {
	who       *person
	finishErr error
}

const (
	fakeLoginURL  = "https://login.example.com/authorize"
	fakeLogoutURL = "https://login.example.com/end-session"
)

func (a *fakeAuth) begin(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, fakeLoginURL, http.StatusFound)
}

func (a *fakeAuth) finish(http.ResponseWriter, *http.Request) error { return a.finishErr }

func (a *fakeAuth) end(http.ResponseWriter, *http.Request) string { return fakeLogoutURL }

func (a *fakeAuth) identify(*http.Request) (person, error) {
	if a.who == nil {
		return person{}, errLoggedOut
	}
	return *a.who, nil
}

// serve sends req to the site and returns the response and what was logged.
func serve(t *testing.T, svc *fakeCampaigns, auth *fakeAuth, req *http.Request) (*httptest.ResponseRecorder, string) {
	t.Helper()
	var logs bytes.Buffer
	h, err := newHandler(svc, auth, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec, logs.String()
}

func TestSitePages(t *testing.T) {
	cases := map[string]struct {
		who              *person
		method           string
		path             string
		form             url.Values
		header           http.Header
		svcErr           error
		expectedStatus   int
		expectedLocation string
		expectedCalls    []string
		expectedBody     []string
		unexpectedBody   []string
		expectedLog      string
	}{
		"someone logged out is sent to log in": {
			method: http.MethodGet, path: "/",
			expectedStatus: http.StatusFound, expectedLocation: "/login",
		},
		"a form from someone logged out is refused": {
			method: http.MethodPost, path: "/campaigns", form: url.Values{"name": {"Baz"}},
			expectedStatus: http.StatusUnauthorized, expectedBody: []string{"not logged in"},
		},
		"an admin sees the campaigns and the form to make one": {
			who: &adminPerson, method: http.MethodGet, path: "/",
			expectedStatus: http.StatusOK, expectedCalls: []string{"campaigns"},
			expectedBody: []string{`href="/campaigns/foo"`, ">Foo<", ">Bar<", "New campaign", "test-admin"},
		},
		"a member doesn't get the form to make a campaign": {
			who: &memberPerson, method: http.MethodGet, path: "/",
			expectedStatus: http.StatusOK, expectedCalls: []string{"campaigns"},
			unexpectedBody: []string{"New campaign"},
		},
		"an admin makes a campaign": {
			who: &adminPerson, method: http.MethodPost, path: "/campaigns", form: url.Values{"name": {"Baz"}},
			expectedStatus: http.StatusSeeOther, expectedLocation: "/campaigns/test-new",
			expectedCalls: []string{"create Baz"},
		},
		"an officer sees the members and can add people": {
			who: &officerPerson, method: http.MethodGet, path: "/campaigns/foo",
			expectedStatus: http.StatusOK, expectedCalls: []string{"campaigns", "members foo"},
			expectedBody: []string{
				"Test Member", "/campaigns/foo/members/102/role", "/campaigns/foo/members/102/remove", "Add someone",
			},
			unexpectedBody: []string{"/ban", "Retire"},
		},
		"an admin can also ban people and retire the campaign": {
			who: &adminPerson, method: http.MethodGet, path: "/campaigns/foo",
			expectedStatus: http.StatusOK, expectedCalls: []string{"campaigns", "members foo"},
			expectedBody: []string{"/campaigns/foo/members/102/ban", "Retire Foo"},
		},
		"a member sees the campaign but not who else is in it": {
			who: &memberPerson, method: http.MethodGet, path: "/campaigns/foo",
			expectedStatus: http.StatusOK, expectedCalls: []string{"campaigns"},
			expectedBody:   []string{"You're in this campaign"},
			unexpectedBody: []string{"Test Member", "Add someone"},
		},
		"a retired campaign's members can be removed but not changed": {
			who: &officerPerson, method: http.MethodGet, path: "/campaigns/bar",
			expectedStatus: http.StatusOK, expectedCalls: []string{"campaigns", "members bar"},
			expectedBody:   []string{"retired", "/campaigns/bar/members/102/remove"},
			unexpectedBody: []string{"/role", "Add someone"},
		},
		"a campaign the visitor can't see isn't found": {
			who: &memberPerson, method: http.MethodGet, path: "/campaigns/test-missing",
			expectedStatus: http.StatusNotFound, expectedCalls: []string{"campaigns"},
		},
		"adding someone looks them up and gives them the role": {
			who: &officerPerson, method: http.MethodPost, path: "/campaigns/foo/members",
			form:           url.Values{"username": {"test-stranger"}, "role": {"member"}},
			expectedStatus: http.StatusSeeOther, expectedLocation: "/campaigns/foo",
			expectedCalls: []string{"user test-stranger", "set-role foo 103 member"},
		},
		"adding someone unknown says who wasn't found": {
			who: &officerPerson, method: http.MethodPost, path: "/campaigns/foo/members",
			form:           url.Values{"username": {"test-nobody"}, "role": {"member"}},
			expectedStatus: http.StatusNotFound, expectedCalls: []string{"user test-nobody"},
			expectedBody: []string{"test-nobody"},
		},
		"changing a role": {
			who: &officerPerson, method: http.MethodPost, path: "/campaigns/foo/members/102/role",
			form:           url.Values{"role": {"officer"}},
			expectedStatus: http.StatusSeeOther, expectedLocation: "/campaigns/foo",
			expectedCalls: []string{"set-role foo 102 officer"},
		},
		"removing someone": {
			who: &officerPerson, method: http.MethodPost, path: "/campaigns/foo/members/102/remove",
			expectedStatus: http.StatusSeeOther, expectedLocation: "/campaigns/foo",
			expectedCalls: []string{"remove foo 102"},
		},
		"banning someone": {
			who: &adminPerson, method: http.MethodPost, path: "/campaigns/foo/members/102/ban",
			expectedStatus: http.StatusSeeOther, expectedLocation: "/campaigns/foo",
			expectedCalls: []string{"ban 102"},
		},
		"retiring a campaign": {
			who: &adminPerson, method: http.MethodPost, path: "/campaigns/foo/retire",
			expectedStatus: http.StatusSeeOther, expectedLocation: "/campaigns/foo",
			expectedCalls: []string{"retire foo"},
		},
		"a refusal says it isn't allowed": {
			who: &officerPerson, method: http.MethodPost, path: "/campaigns/foo/retire",
			svcErr:         fmt.Errorf("retiring: %w", campaign.ErrForbidden),
			expectedStatus: http.StatusForbidden, expectedCalls: []string{"retire foo"},
			expectedBody: []string{"have permission to do that"},
		},
		"a problem with what was sent says what": {
			who: &adminPerson, method: http.MethodPost, path: "/campaigns", form: url.Values{"name": {" "}},
			svcErr:         fmt.Errorf("a name is required: %w", campaign.ErrInvalid),
			expectedStatus: http.StatusBadRequest, expectedCalls: []string{"create  "},
			expectedBody: []string{"a name is required"},
		},
		"an unexpected failure is logged and not shown": {
			who: &adminPerson, method: http.MethodGet, path: "/",
			svcErr:         errors.New("test-secret-detail"),
			expectedStatus: http.StatusInternalServerError, expectedCalls: []string{"campaigns"},
			unexpectedBody: []string{"test-secret-detail"}, expectedLog: "test-secret-detail",
		},
		"a form sent from another site is refused": {
			who: &adminPerson, method: http.MethodPost, path: "/campaigns", form: url.Values{"name": {"Baz"}},
			header:         http.Header{"Sec-Fetch-Site": {"cross-site"}},
			expectedStatus: http.StatusForbidden,
		},
		"logging in goes to the provider": {
			method: http.MethodGet, path: "/login",
			expectedStatus: http.StatusFound, expectedLocation: fakeLoginURL,
		},
		"logging out goes to the provider's logout": {
			who: &adminPerson, method: http.MethodPost, path: "/logout",
			expectedStatus: http.StatusSeeOther, expectedLocation: fakeLogoutURL,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc := newFakeCampaigns()
			svc.err = tc.svcErr
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.form.Encode()))
			if tc.form != nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			for k, v := range tc.header {
				req.Header[k] = v
			}

			rec, logs := serve(t, svc, &fakeAuth{who: tc.who}, req)
			if rec.Code != tc.expectedStatus {
				t.Errorf("expected: status %d; received: %d", tc.expectedStatus, rec.Code)
			}
			if location := rec.Header().Get("Location"); location != tc.expectedLocation {
				t.Errorf("expected: location %q; received: %q", tc.expectedLocation, location)
			}
			if !reflect.DeepEqual(svc.calls, tc.expectedCalls) {
				t.Errorf("expected: calls %q; received: %q", tc.expectedCalls, svc.calls)
			}
			body := rec.Body.String()
			for _, s := range tc.expectedBody {
				if !strings.Contains(body, s) {
					t.Errorf("expected: the page to contain %q; received: %s", s, body)
				}
			}
			for _, s := range tc.unexpectedBody {
				if strings.Contains(body, s) {
					t.Errorf("expected: the page not to contain %q; received: %s", s, body)
				}
			}
			if !strings.Contains(logs, tc.expectedLog) {
				t.Errorf("expected: the log to contain %q; received: %q", tc.expectedLog, logs)
			}
		})
	}
}

func TestSiteCallback(t *testing.T) {
	cases := map[string]struct {
		finishErr        error
		expectedStatus   int
		expectedLocation string
		expectedLog      string
	}{
		"a login that works goes to the campaigns": {
			expectedStatus: http.StatusSeeOther, expectedLocation: "/",
		},
		"a login that fails says so and is logged": {
			finishErr:      errors.New("test-state-mismatch"),
			expectedStatus: http.StatusBadRequest, expectedLog: "test-state-mismatch",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/callback?code=test-code&state=test-state", nil)
			rec, logs := serve(t, newFakeCampaigns(), &fakeAuth{finishErr: tc.finishErr}, req)
			if rec.Code != tc.expectedStatus {
				t.Errorf("expected: status %d; received: %d", tc.expectedStatus, rec.Code)
			}
			if location := rec.Header().Get("Location"); location != tc.expectedLocation {
				t.Errorf("expected: location %q; received: %q", tc.expectedLocation, location)
			}
			if !strings.Contains(logs, tc.expectedLog) {
				t.Errorf("expected: the log to contain %q; received: %q", tc.expectedLog, logs)
			}
		})
	}
}

func TestSiteEscapesWhatPeopleWrote(t *testing.T) {
	svc := newFakeCampaigns()
	svc.campaigns = []campaign.Campaign{{Id: fooId, Name: "<script>test</script>", State: campaign.StateActive}}
	rec, _ := serve(t, svc, &fakeAuth{who: &adminPerson}, httptest.NewRequest(http.MethodGet, "/", nil))
	if body := rec.Body.String(); strings.Contains(body, "<script>test") || !strings.Contains(body, "&lt;script&gt;test") {
		t.Errorf("expected: the name escaped; received: %s", body)
	}
}

func TestSiteHeadersAndStatic(t *testing.T) {
	cases := map[string]struct {
		path           string
		expectedStatus int
		expectedType   string
	}{
		"the health check answers without a login": {path: "/healthz", expectedStatus: http.StatusOK},
		"the stylesheet is served": {
			path: "/static/style.css", expectedStatus: http.StatusOK, expectedType: "text/css",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec, _ := serve(t, newFakeCampaigns(), &fakeAuth{}, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if rec.Code != tc.expectedStatus {
				t.Errorf("expected: status %d; received: %d", tc.expectedStatus, rec.Code)
			}
			if received := rec.Header().Get("Content-Type"); !strings.HasPrefix(received, tc.expectedType) {
				t.Errorf("expected: content type %q; received: %q", tc.expectedType, received)
			}
			if received := rec.Header().Get("Content-Security-Policy"); !strings.Contains(received, "frame-ancestors 'none'") {
				t.Errorf("expected: a content security policy; received: %q", received)
			}
		})
	}
}
