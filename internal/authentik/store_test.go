package authentik_test

import (
	"cmp"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/pixil98/campaign-manager/internal/authentik"
	"github.com/pixil98/campaign-manager/internal/campaign"
)

const (
	fooId campaign.Id = "foo"
	barId campaign.Id = "bar"
	// goneId is a campaign with role groups but no group of its own.
	goneId campaign.Id = "gone"
	// missingId has no groups at all.
	missingId campaign.Id = "test-missing"

	officerPk int32 = 101
	memberPk  int32 = 102
	// strangerPk is an account in no campaign.
	strangerPk int32 = 103

	officerUser  campaign.UserId = "101"
	memberUser   campaign.UserId = "102"
	strangerUser campaign.UserId = "103"
	unknownUser  campaign.UserId = "999"
	// malformedUser can't be an authentik pk.
	malformedUser campaign.UserId = "not-a-pk"
)

var (
	officerPermissions = []string{"read", "write", "manage"}
	memberPermissions  = []string{"read", "write"}
)

// campaignAttributes is a campaign group's attributes, as DESIGN.md gives
// them.
func campaignAttributes(id campaign.Id, name string, state campaign.State) map[string]any {
	return roundTrip(map[string]any{"campaign_manager": map[string]any{
		"kind": "campaign", "campaign": id, "name": name, "state": state,
	}})
}

// roleAttributes is a role group's attributes, as DESIGN.md gives them.
func roleAttributes(id campaign.Id, r campaign.Role, permissions []string) map[string]any {
	if permissions == nil {
		permissions = []string{}
	}
	return roundTrip(map[string]any{"campaign_manager": map[string]any{
		"kind": "role", "campaign": id, "role": r, "permissions": permissions,
	}})
}

// seed gives f three accounts and campaign foo, with an officer and a member.
func seed(f *fakeAuthentik) {
	f.addUser(officerPk, "test-officer", "Test Officer")
	f.addUser(memberPk, "test-member", "Test Member")
	f.addUser(strangerPk, "test-stranger", "Test Stranger")
	f.addGroup("campaigns-foo", "campaigns", campaignAttributes(fooId, "Foo", campaign.StateActive))
	f.addGroup("campaigns-foo-officer", "campaigns-foo",
		roleAttributes(fooId, campaign.RoleOfficer, officerPermissions), officerPk)
	f.addGroup("campaigns-foo-member", "campaigns-foo",
		roleAttributes(fooId, campaign.RoleMember, memberPermissions), memberPk)
}

func TestNewStoreRefusesBadArguments(t *testing.T) {
	cases := map[string]struct {
		url    string
		client *http.Client
	}{
		"a URL with no host":  {url: "/just/a/path", client: http.DefaultClient},
		"a URL that's broken": {url: "http://[::1", client: http.DefaultClient},
		"no HTTP client":      {url: "https://authentik.example.com"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := authentik.NewStore(tc.url, tc.client); err == nil {
				t.Errorf("expected: an error; received: none")
			}
		})
	}
}

func TestStoreCampaigns(t *testing.T) {
	f, store := newFakeAuthentik(t)
	seed(f)
	f.addGroup("campaigns-bar", "campaigns", campaignAttributes(barId, "Bar", campaign.StateRetired))
	f.addGroup("test-other-app", "", map[string]any{"other_app": true})
	f.addGroup("campaigns-broken", "campaigns", map[string]any{"campaign_manager": map[string]any{"kind": "test-kind"}})

	received, err := store.Campaigns(t.Context())
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	slices.SortFunc(received, func(a, b campaign.Campaign) int { return cmp.Compare(a.Id, b.Id) })
	expected := []campaign.Campaign{
		{Id: barId, Name: "Bar", State: campaign.StateRetired},
		{Id: fooId, Name: "Foo", State: campaign.StateActive},
	}
	if !reflect.DeepEqual(received, expected) {
		t.Errorf("expected: %v; received: %v", expected, received)
	}
}

func TestStoreCampaign(t *testing.T) {
	cases := map[string]struct {
		id          campaign.Id
		expected    campaign.Campaign
		expectedErr error
	}{
		"a campaign is read from its group": {
			id:       fooId,
			expected: campaign.Campaign{Id: fooId, Name: "Foo", State: campaign.StateActive},
		},
		"a campaign with no group isn't found": {
			id:          missingId,
			expectedErr: campaign.ErrNotFound,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, store := newFakeAuthentik(t)
			seed(f)
			received, err := store.Campaign(t.Context(), tc.id)
			if !errors.Is(err, tc.expectedErr) {
				t.Fatalf("expected: %v; received: %v", tc.expectedErr, err)
			}
			if received != tc.expected {
				t.Errorf("expected: %v; received: %v", tc.expected, received)
			}
		})
	}
}

func TestStoreCreateCampaign(t *testing.T) {
	cases := map[string]struct {
		campaign    campaign.Campaign
		expectedErr error
	}{
		"a campaign's group goes under the base group": {
			campaign: campaign.Campaign{Id: barId, Name: "Bar", State: campaign.StateActive},
		},
		"a campaign that has a group already is refused": {
			campaign:    campaign.Campaign{Id: fooId, Name: "Foo again", State: campaign.StateActive},
			expectedErr: campaign.ErrExists,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, store := newFakeAuthentik(t)
			seed(f)
			err := store.CreateCampaign(t.Context(), tc.campaign)
			if !errors.Is(err, tc.expectedErr) {
				t.Fatalf("expected: %v; received: %v", tc.expectedErr, err)
			}
			if tc.expectedErr != nil {
				return
			}
			g := f.group("campaigns-bar")
			if g == nil {
				t.Fatalf("expected: group campaigns-bar; received: none")
			}
			if parent := f.parentName(g); parent != "campaigns" {
				t.Errorf("expected: parent campaigns; received: %q", parent)
			}
			expected := campaignAttributes(barId, "Bar", campaign.StateActive)
			if !reflect.DeepEqual(g.attributes, expected) {
				t.Errorf("expected: %v; received: %v", expected, g.attributes)
			}
		})
	}
}

func TestStoreCreateCampaignNeedsTheBaseGroup(t *testing.T) {
	f, store := newFakeAuthentik(t)
	f.groups = nil
	err := store.CreateCampaign(t.Context(), campaign.Campaign{Id: barId, Name: "Bar", State: campaign.StateActive})
	if err == nil {
		t.Errorf("expected: an error; received: none")
	}
}

func TestStoreUpdateCampaign(t *testing.T) {
	cases := map[string]struct {
		campaign    campaign.Campaign
		expected    map[string]any
		expectedErr error
	}{
		"the record changes and the group's other attributes stay": {
			campaign: campaign.Campaign{Id: fooId, Name: "Foo", State: campaign.StateRetired},
			expected: roundTrip(map[string]any{
				"other_app":        "kept",
				"campaign_manager": campaignAttributes(fooId, "Foo", campaign.StateRetired)["campaign_manager"],
			}),
		},
		"a campaign with no group isn't found": {
			campaign:    campaign.Campaign{Id: missingId, Name: "Missing", State: campaign.StateRetired},
			expectedErr: campaign.ErrNotFound,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, store := newFakeAuthentik(t)
			seed(f)
			f.mu.Lock()
			f.groupNamed("campaigns-foo").attributes["other_app"] = "kept"
			f.mu.Unlock()

			err := store.UpdateCampaign(t.Context(), tc.campaign)
			if !errors.Is(err, tc.expectedErr) {
				t.Fatalf("expected: %v; received: %v", tc.expectedErr, err)
			}
			if tc.expectedErr != nil {
				return
			}
			if received := f.group("campaigns-foo").attributes; !reflect.DeepEqual(received, tc.expected) {
				t.Errorf("expected: %v; received: %v", tc.expected, received)
			}
		})
	}
}

func TestStorePutGrant(t *testing.T) {
	cases := map[string]struct {
		grant       campaign.Grant
		duplicate   bool
		expectedErr error
		// expected is the attributes of each group named here afterwards.
		expected map[string]map[string]any
		// expectedUsers is the members of each group named here afterwards.
		expectedUsers map[string][]int32
	}{
		"a grant that's missing is made under its campaign's group": {
			grant: campaign.Grant{Campaign: barId, Role: campaign.RoleMember, Permissions: []campaign.Permission{
				campaign.PermissionRead, campaign.PermissionWrite,
			}},
			expected: map[string]map[string]any{
				"campaigns-bar-member": roleAttributes(barId, campaign.RoleMember, memberPermissions),
			},
		},
		"a grant with no permissions is written as an empty list": {
			grant: campaign.Grant{Campaign: barId, Role: campaign.RoleOfficer},
			expected: map[string]map[string]any{
				"campaigns-bar-officer": roleAttributes(barId, campaign.RoleOfficer, nil),
			},
		},
		"a grant that exists is changed in place": {
			grant: campaign.Grant{Campaign: fooId, Role: campaign.RoleMember},
			expected: map[string]map[string]any{
				"campaigns-foo-member": roleAttributes(fooId, campaign.RoleMember, nil),
			},
			expectedUsers: map[string][]int32{"campaigns-foo-member": {memberPk}},
		},
		"every copy of a duplicate grant is changed": {
			grant:     campaign.Grant{Campaign: fooId, Role: campaign.RoleMember},
			duplicate: true,
			expected: map[string]map[string]any{
				"campaigns-foo-member":      roleAttributes(fooId, campaign.RoleMember, nil),
				"campaigns-foo-member-copy": roleAttributes(fooId, campaign.RoleMember, nil),
			},
		},
		"a grant for a campaign with no group isn't made": {
			grant:       campaign.Grant{Campaign: missingId, Role: campaign.RoleMember},
			expectedErr: campaign.ErrNotFound,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, store := newFakeAuthentik(t)
			seed(f)
			f.addGroup("campaigns-bar", "campaigns", campaignAttributes(barId, "Bar", campaign.StateActive))
			if tc.duplicate {
				f.addGroup("campaigns-foo-member-copy", "campaigns-foo",
					roleAttributes(fooId, campaign.RoleMember, memberPermissions))
			}

			err := store.PutGrant(t.Context(), tc.grant)
			if !errors.Is(err, tc.expectedErr) {
				t.Fatalf("expected: %v; received: %v", tc.expectedErr, err)
			}
			for name, expected := range tc.expected {
				g := f.group(name)
				if g == nil {
					t.Fatalf("expected: group %s; received: none", name)
				}
				if !reflect.DeepEqual(g.attributes, expected) {
					t.Errorf("group %s: expected: %v; received: %v", name, expected, g.attributes)
				}
				if parent := f.parentName(g); parent != "campaigns-"+string(tc.grant.Campaign) {
					t.Errorf("group %s: expected: parent campaigns-%s; received: %q", name, tc.grant.Campaign, parent)
				}
			}
			for name, expected := range tc.expectedUsers {
				if received := f.group(name).users; !slices.Equal(received, expected) {
					t.Errorf("group %s: expected: members %v; received: %v", name, expected, received)
				}
			}
		})
	}
}

func TestStoreGrants(t *testing.T) {
	f, store := newFakeAuthentik(t)
	seed(f)
	f.addGroup("campaigns-foo-member-copy", "campaigns-foo", roleAttributes(fooId, campaign.RoleMember, nil))
	f.addGroup("campaigns-gone-member", "campaigns", roleAttributes(goneId, campaign.RoleMember, memberPermissions))

	received, err := store.Grants(t.Context())
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	slices.SortFunc(received, func(a, b campaign.Grant) int {
		return cmp.Or(cmp.Compare(a.Campaign, b.Campaign), cmp.Compare(a.Role, b.Role), len(a.Permissions)-len(b.Permissions))
	})
	read, write, manage := campaign.PermissionRead, campaign.PermissionWrite, campaign.PermissionManage
	expected := []campaign.Grant{
		{Campaign: fooId, Role: campaign.RoleMember, Permissions: []campaign.Permission{}},
		{Campaign: fooId, Role: campaign.RoleMember, Permissions: []campaign.Permission{read, write}},
		{Campaign: fooId, Role: campaign.RoleOfficer, Permissions: []campaign.Permission{read, write, manage}},
		{Campaign: goneId, Role: campaign.RoleMember, Permissions: []campaign.Permission{read, write}},
	}
	if !reflect.DeepEqual(received, expected) {
		t.Errorf("expected: %v; received: %v", expected, received)
	}
}

func TestStoreMembers(t *testing.T) {
	cases := map[string]struct {
		id          campaign.Id
		expected    []campaign.Member
		expectedErr error
	}{
		"each role group's members hold its role, listed once": {
			id: fooId,
			expected: []campaign.Member{
				{User: campaign.User{Id: officerUser, Username: "test-officer", Name: "Test Officer"}, Role: campaign.RoleOfficer},
				{User: campaign.User{Id: memberUser, Username: "test-member", Name: "Test Member"}, Role: campaign.RoleMember},
			},
		},
		"a campaign with no group isn't found": {
			id:          missingId,
			expectedErr: campaign.ErrNotFound,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, store := newFakeAuthentik(t)
			seed(f)
			f.addGroup("campaigns-foo-member-copy", "campaigns-foo",
				roleAttributes(fooId, campaign.RoleMember, memberPermissions), memberPk)

			received, err := store.Members(t.Context(), tc.id)
			if !errors.Is(err, tc.expectedErr) {
				t.Fatalf("expected: %v; received: %v", tc.expectedErr, err)
			}
			slices.SortFunc(received, func(a, b campaign.Member) int { return cmp.Compare(a.User.Id, b.User.Id) })
			if !reflect.DeepEqual(received, tc.expected) {
				t.Errorf("expected: %v; received: %v", tc.expected, received)
			}
		})
	}
}

func TestStoreAddMember(t *testing.T) {
	cases := map[string]struct {
		id            campaign.Id
		role          campaign.Role
		user          campaign.UserId
		duplicate     bool
		expectedErr   error
		expectedUsers []int32
	}{
		"someone is added to the role's group": {
			id: fooId, role: campaign.RoleMember, user: strangerUser,
			expectedUsers: []int32{memberPk, strangerPk},
		},
		"adding someone who holds the role changes nothing": {
			id: fooId, role: campaign.RoleMember, user: memberUser,
			expectedUsers: []int32{memberPk},
		},
		"an account that doesn't exist isn't found": {
			id: fooId, role: campaign.RoleMember, user: unknownUser,
			expectedErr: campaign.ErrNotFound, expectedUsers: []int32{memberPk},
		},
		"an Id that can't be an account isn't found": {
			id: fooId, role: campaign.RoleMember, user: malformedUser,
			expectedErr: campaign.ErrNotFound, expectedUsers: []int32{memberPk},
		},
		"a role with no group isn't found": {
			id: missingId, role: campaign.RoleMember, user: strangerUser,
			expectedErr: campaign.ErrNotFound, expectedUsers: []int32{memberPk},
		},
		"a role with two groups is refused": {
			id: fooId, role: campaign.RoleMember, user: strangerUser, duplicate: true,
			expectedErr: campaign.ErrInconsistent, expectedUsers: []int32{memberPk},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, store := newFakeAuthentik(t)
			seed(f)
			if tc.duplicate {
				f.addGroup("campaigns-foo-member-copy", "campaigns-foo",
					roleAttributes(fooId, campaign.RoleMember, memberPermissions))
			}

			err := store.AddMember(t.Context(), tc.id, tc.role, tc.user)
			if !errors.Is(err, tc.expectedErr) {
				t.Fatalf("expected: %v; received: %v", tc.expectedErr, err)
			}
			if received := f.group("campaigns-foo-member").users; !slices.Equal(received, tc.expectedUsers) {
				t.Errorf("expected: members %v; received: %v", tc.expectedUsers, received)
			}
		})
	}
}

func TestStoreRemoveMember(t *testing.T) {
	cases := map[string]struct {
		user          campaign.UserId
		expectedUsers []int32
	}{
		"someone is taken out of every group for the role": {
			user: memberUser,
		},
		"removing someone who doesn't hold the role changes nothing": {
			user: strangerUser, expectedUsers: []int32{memberPk},
		},
		"removing an account that doesn't exist changes nothing": {
			user: unknownUser, expectedUsers: []int32{memberPk},
		},
		"removing an Id that can't be an account changes nothing": {
			user: malformedUser, expectedUsers: []int32{memberPk},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, store := newFakeAuthentik(t)
			seed(f)
			f.addGroup("campaigns-foo-member-copy", "campaigns-foo",
				roleAttributes(fooId, campaign.RoleMember, memberPermissions), memberPk)

			if err := store.RemoveMember(t.Context(), fooId, campaign.RoleMember, tc.user); err != nil {
				t.Fatalf("expected: no error; received: %v", err)
			}
			for _, name := range []string{"campaigns-foo-member", "campaigns-foo-member-copy"} {
				if received := f.group(name).users; !slices.Equal(received, tc.expectedUsers) {
					t.Errorf("group %s: expected: members %v; received: %v", name, tc.expectedUsers, received)
				}
			}
		})
	}
}

func TestStoreDeactivate(t *testing.T) {
	cases := map[string]struct {
		user           campaign.UserId
		expectedErr    error
		expectedActive bool
	}{
		"an account is turned off": {
			user: memberUser,
		},
		"an account that doesn't exist isn't found": {
			user: unknownUser, expectedErr: campaign.ErrNotFound, expectedActive: true,
		},
		"an Id that can't be an account isn't found": {
			user: malformedUser, expectedErr: campaign.ErrNotFound, expectedActive: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, store := newFakeAuthentik(t)
			seed(f)
			err := store.Deactivate(t.Context(), tc.user)
			if !errors.Is(err, tc.expectedErr) {
				t.Fatalf("expected: %v; received: %v", tc.expectedErr, err)
			}
			if received := f.userActive(memberPk); received != tc.expectedActive {
				t.Errorf("expected: active %t; received: %t", tc.expectedActive, received)
			}
		})
	}
}

func TestStoreDeactivateReportsARefusal(t *testing.T) {
	f, store := newFakeAuthentik(t)
	seed(f)
	f.users[memberPk].refused = true

	err := store.Deactivate(t.Context(), memberUser)
	if err == nil || errors.Is(err, campaign.ErrNotFound) {
		t.Errorf("expected: an error that isn't ErrNotFound; received: %v", err)
	}
	if !f.userActive(memberPk) {
		t.Errorf("expected: the account still active; received: inactive")
	}
}

func TestStoreCheck(t *testing.T) {
	cases := map[string]struct {
		seed        func(f *fakeAuthentik)
		expectedErr error
	}{
		"groups as campaign-manager keeps them pass": {
			seed: func(*fakeAuthentik) {},
		},
		"someone in a campaign's own group is reported": {
			seed: func(f *fakeAuthentik) {
				f.mu.Lock()
				defer f.mu.Unlock()
				g := f.groupNamed("campaigns-foo")
				g.users = append(g.users, strangerPk)
			},
			expectedErr: campaign.ErrInconsistent,
		},
		"a record that can't be read is reported": {
			seed: func(f *fakeAuthentik) {
				f.addGroup("campaigns-broken", "campaigns", map[string]any{"campaign_manager": "test-not-a-record"})
			},
			expectedErr: campaign.ErrInconsistent,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, store := newFakeAuthentik(t)
			seed(f)
			tc.seed(f)
			if err := store.Check(t.Context()); !errors.Is(err, tc.expectedErr) {
				t.Errorf("expected: %v; received: %v", tc.expectedErr, err)
			}
		})
	}
}

// TestStoreWithService runs the core's operations against the store, to
// check the two agree on what the Store contract means.
func TestStoreWithService(t *testing.T) {
	f, store := newFakeAuthentik(t)
	seed(f)
	svc, err := campaign.NewService(store)
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	admin := campaign.Caller{Admin: true}
	ctx := t.Context()

	c, err := svc.Create(ctx, admin, "Test Campaign")
	if err != nil {
		t.Fatalf("creating: expected: no error; received: %v", err)
	}
	officerGroup := "campaigns-" + string(c.Id) + "-officer"
	memberGroup := "campaigns-" + string(c.Id) + "-member"
	if err := svc.SetRole(ctx, admin, c.Id, strangerUser, campaign.RoleMember); err != nil {
		t.Fatalf("adding: expected: no error; received: %v", err)
	}
	if err := svc.SetRole(ctx, admin, c.Id, strangerUser, campaign.RoleOfficer); err != nil {
		t.Fatalf("changing role: expected: no error; received: %v", err)
	}
	if received := f.group(memberGroup).users; len(received) != 0 {
		t.Errorf("expected: no members; received: %v", received)
	}
	if received := f.group(officerGroup).users; !slices.Equal(received, []int32{strangerPk}) {
		t.Errorf("expected: officers %v; received: %v", []int32{strangerPk}, received)
	}

	if err := svc.Retire(ctx, admin, c.Id); err != nil {
		t.Fatalf("retiring: expected: no error; received: %v", err)
	}
	if err := svc.Converge(ctx); err != nil {
		t.Fatalf("cleanup pass: expected: no error; received: %v", err)
	}
	expected := roleAttributes(c.Id, campaign.RoleOfficer, nil)
	if received := f.group(officerGroup).attributes; !reflect.DeepEqual(received, expected) {
		t.Errorf("expected: %v; received: %v", expected, received)
	}
	if received := f.group(officerGroup).users; !slices.Equal(received, []int32{strangerPk}) {
		t.Errorf("expected: retiring keeps officers %v; received: %v", []int32{strangerPk}, received)
	}
}

func TestStoreUser(t *testing.T) {
	cases := map[string]struct {
		username    string
		expected    campaign.User
		expectedErr error
	}{
		"a person is found by username": {
			username: "test-member",
			expected: campaign.User{Id: memberUser, Username: "test-member", Name: "Test Member"},
		},
		"an unknown username isn't found": {
			username: "test-nobody", expectedErr: campaign.ErrNotFound,
		},
		"a service account isn't found": {
			username: "test-service", expectedErr: campaign.ErrNotFound,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, store := newFakeAuthentik(t)
			seed(f)
			f.addUser(104, "test-service", "Test Service").service = true
			received, err := store.User(t.Context(), tc.username)
			if !errors.Is(err, tc.expectedErr) {
				t.Fatalf("expected: %v; received: %v", tc.expectedErr, err)
			}
			if received != tc.expected {
				t.Errorf("expected: %v; received: %v", tc.expected, received)
			}
		})
	}
}
