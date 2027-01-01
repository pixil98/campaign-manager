package campaign_test

import (
	"errors"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pixil98/campaign-manager/internal/campaign"
)

const (
	fooId   campaign.Id     = "foo"
	barId   campaign.Id     = "bar"
	bazId   campaign.Id     = "baz"
	fooUser campaign.UserId = "foo-user"
	barUser campaign.UserId = "bar-user"
	// missingId is no campaign's or account's Id.
	missingId = "test-missing"
	// testRole isn't in the role table.
	testRole campaign.Role = "test-role"
)

var (
	fooCampaign = campaign.Campaign{Id: fooId, Name: "Foo", State: campaign.StateActive}
	barCampaign = campaign.Campaign{Id: barId, Name: "Bar", State: campaign.StateActive}
	bazCampaign = campaign.Campaign{Id: bazId, Name: "Baz", State: campaign.StateRetired}
	idPattern   = regexp.MustCompile(`^[a-z0-9]{8}$`)
)

// longName is n characters, each more than one byte, so it tests the limit is
// on characters.
func longName(n int) string {
	return strings.Repeat("é", n)
}

func TestNewServiceRefusesNoStore(t *testing.T) {
	if _, err := campaign.NewService(nil); err == nil {
		t.Errorf("expected: an error; received: nil")
	}
}

func TestServiceCreate(t *testing.T) {
	cases := map[string]struct {
		caller       campaign.Caller
		name         string
		expectedName string
		expectedErr  error
	}{
		"an admin creates a campaign":    {caller: adminCaller, name: "Foo", expectedName: "Foo"},
		"the name is trimmed":            {caller: adminCaller, name: "  Foo \n", expectedName: "Foo"},
		"an officer can't create one":    {caller: officerOf(fooId), name: "Foo", expectedErr: campaign.ErrForbidden},
		"a name is required":             {caller: adminCaller, name: " \t ", expectedErr: campaign.ErrInvalid},
		"a name can be 200 characters":   {caller: adminCaller, name: longName(200), expectedName: longName(200)},
		"a name can't be 201 characters": {caller: adminCaller, name: longName(201), expectedErr: campaign.ErrInvalid},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			s := newTestService(t, store)

			c, err := s.Create(t.Context(), test.caller, test.name)
			if !errors.Is(err, test.expectedErr) {
				t.Fatalf("expected: %v; received: %v", test.expectedErr, err)
			}
			if test.expectedErr != nil {
				if len(store.campaigns) != 0 || len(store.grants) != 0 {
					t.Errorf("expected: nothing stored; received: %v and %v", store.campaigns, store.grants)
				}
				return
			}
			if c.Name != test.expectedName || c.State != campaign.StateActive || !idPattern.MatchString(string(c.Id)) {
				t.Errorf("expected: an active campaign named %q with a generated Id; received: %+v", test.expectedName, c)
			}
			if stored := store.campaigns[c.Id]; stored != c {
				t.Errorf("expected: %+v stored; received: %+v", c, stored)
			}
			if expected, received := expectedGrants(c), store.grantsFor(c.Id); !reflect.DeepEqual(expected, received) {
				t.Errorf("expected: %v; received: %v", expected, received)
			}
		})
	}
}

func TestServiceCreateLeavesAFailedGrantToConverge(t *testing.T) {
	store := newFakeStore()
	store.failPutGrant = func(g campaign.Grant) error {
		if g.Role == campaign.RoleOfficer {
			return errTest
		}
		return nil
	}
	s := newTestService(t, store)

	_, err := s.Create(t.Context(), adminCaller, "Foo")
	if !errors.Is(err, errTest) {
		t.Fatalf("expected: %v; received: %v", errTest, err)
	}
	ids := slices.Collect(maps.Keys(store.campaigns))
	if len(ids) != 1 {
		t.Fatalf("expected: the campaign stored; received: %v", store.campaigns)
	}
	c := store.campaigns[ids[0]]
	if received := store.grantsFor(c.Id); len(received) != 1 || received[0].Role != campaign.RoleMember {
		t.Fatalf("expected: only the member grant; received: %v", received)
	}

	store.failPutGrant = nil
	if err := s.Converge(t.Context()); err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	if expected, received := expectedGrants(c), store.grantsFor(c.Id); !reflect.DeepEqual(expected, received) {
		t.Errorf("expected: %v; received: %v", expected, received)
	}
}

func TestServiceCampaigns(t *testing.T) {
	cases := map[string]struct {
		caller   campaign.Caller
		expected []campaign.Campaign
	}{
		"an admin sees every campaign, by name": {
			caller:   adminCaller,
			expected: []campaign.Campaign{barCampaign, bazCampaign, fooCampaign},
		},
		"anyone else sees the campaigns they hold a permission in": {
			caller:   memberOf(fooId),
			expected: []campaign.Campaign{fooCampaign},
		},
		"someone in no campaign sees none": {
			caller:   campaign.Caller{},
			expected: []campaign.Campaign{},
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			store.seedCampaign(fooCampaign)
			store.seedCampaign(barCampaign)
			store.seedCampaign(bazCampaign)
			s := newTestService(t, store)

			received, err := s.Campaigns(t.Context(), test.caller)
			if err != nil {
				t.Fatalf("expected: no error; received: %v", err)
			}
			if !slices.Equal(test.expected, received) {
				t.Errorf("expected: %v; received: %v", test.expected, received)
			}
		})
	}
}

func TestServiceRetire(t *testing.T) {
	cases := map[string]struct {
		caller      campaign.Caller
		id          campaign.Id
		expectedErr error
	}{
		"an admin retires a campaign": {caller: adminCaller, id: fooId},
		"an officer can't retire their campaign": {
			caller: officerOf(fooId), id: fooId, expectedErr: campaign.ErrForbidden,
		},
		"a missing campaign can't be retired": {
			caller: adminCaller, id: missingId, expectedErr: campaign.ErrNotFound,
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			store.seedCampaign(fooCampaign)
			store.seedUser(fooUser)
			store.seedMember(fooId, campaign.RoleMember, fooUser)
			s := newTestService(t, store)

			err := s.Retire(t.Context(), test.caller, test.id)
			if !errors.Is(err, test.expectedErr) {
				t.Fatalf("expected: %v; received: %v", test.expectedErr, err)
			}
			expected := fooCampaign
			if test.expectedErr == nil {
				expected.State = campaign.StateRetired
			}
			if received := store.campaigns[fooId]; received != expected {
				t.Errorf("expected: %+v; received: %+v", expected, received)
			}
			if e, r := expectedGrants(expected), store.grantsFor(fooId); !reflect.DeepEqual(e, r) {
				t.Errorf("expected: %v; received: %v", e, r)
			}
			if received := store.holds(fooId, fooUser); !slices.Equal([]campaign.Role{campaign.RoleMember}, received) {
				t.Errorf("expected: the member kept; received: %v", received)
			}
		})
	}
}

func TestServiceRetireEmptiesGrantsAfterRetiring(t *testing.T) {
	store := newFakeStore()
	store.seedCampaign(fooCampaign)
	s := newTestService(t, store)

	if err := s.Retire(t.Context(), adminCaller, fooId); err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	expected := []string{
		"update campaign foo to retired",
		"put grant foo member []",
		"put grant foo officer []",
	}
	if !slices.Equal(expected, store.writes) {
		t.Errorf("expected: %q; received: %q", expected, store.writes)
	}
}

func TestServiceMembers(t *testing.T) {
	cases := map[string]struct {
		caller      campaign.Caller
		expectedErr error
	}{
		"an officer lists their campaign's members":   {caller: officerOf(fooId)},
		"an admin lists any campaign's members":       {caller: adminCaller},
		"a member can't list them":                    {caller: memberOf(fooId), expectedErr: campaign.ErrForbidden},
		"an officer of another campaign can't either": {caller: officerOf(barId), expectedErr: campaign.ErrForbidden},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			store.seedCampaign(fooCampaign)
			store.seedUser(fooUser)
			store.seedUser(barUser)
			store.seedMember(fooId, campaign.RoleMember, fooUser)
			store.seedMember(fooId, campaign.RoleOfficer, barUser)
			s := newTestService(t, store)

			received, err := s.Members(t.Context(), test.caller, fooId)
			if !errors.Is(err, test.expectedErr) {
				t.Fatalf("expected: %v; received: %v", test.expectedErr, err)
			}
			if test.expectedErr != nil {
				return
			}
			expected := []campaign.Member{
				{User: store.users[barUser], Role: campaign.RoleOfficer},
				{User: store.users[fooUser], Role: campaign.RoleMember},
			}
			if !slices.Equal(expected, received) {
				t.Errorf("expected: %v; received: %v", expected, received)
			}
		})
	}
}

func TestServiceSetRole(t *testing.T) {
	cases := map[string]struct {
		caller         campaign.Caller
		id             campaign.Id
		held           []campaign.Role
		role           campaign.Role
		expectedErr    error
		expectedHeld   []campaign.Role
		expectedWrites []string
	}{
		"an officer adds someone as a member": {
			caller:         officerOf(fooId),
			id:             fooId,
			role:           campaign.RoleMember,
			expectedHeld:   []campaign.Role{campaign.RoleMember},
			expectedWrites: []string{"add foo-user to foo as member"},
		},
		"an admin adds someone to any campaign": {
			caller:         adminCaller,
			id:             fooId,
			role:           campaign.RoleOfficer,
			expectedHeld:   []campaign.Role{campaign.RoleOfficer},
			expectedWrites: []string{"add foo-user to foo as officer"},
		},
		"changing a role takes the old one away first": {
			caller:       officerOf(fooId),
			id:           fooId,
			held:         []campaign.Role{campaign.RoleMember},
			role:         campaign.RoleOfficer,
			expectedHeld: []campaign.Role{campaign.RoleOfficer},
			expectedWrites: []string{
				"remove foo-user from foo as member",
				"add foo-user to foo as officer",
			},
		},
		"someone holding two roles is left with the one asked for": {
			caller:         officerOf(fooId),
			id:             fooId,
			held:           []campaign.Role{campaign.RoleMember, campaign.RoleOfficer},
			role:           campaign.RoleMember,
			expectedHeld:   []campaign.Role{campaign.RoleMember},
			expectedWrites: []string{"remove foo-user from foo as officer"},
		},
		"giving someone the role they hold changes nothing": {
			caller:       officerOf(fooId),
			id:           fooId,
			held:         []campaign.Role{campaign.RoleMember},
			role:         campaign.RoleMember,
			expectedHeld: []campaign.Role{campaign.RoleMember},
		},
		"a member can't add people": {
			caller:      memberOf(fooId),
			id:          fooId,
			role:        campaign.RoleMember,
			expectedErr: campaign.ErrForbidden,
		},
		"an officer of another campaign can't add people": {
			caller:      officerOf(barId),
			id:          fooId,
			role:        campaign.RoleMember,
			expectedErr: campaign.ErrForbidden,
		},
		"nobody can add people to a retired campaign": {
			caller:      adminCaller,
			id:          bazId,
			role:        campaign.RoleMember,
			expectedErr: campaign.ErrRetired,
		},
		"the role has to be in the role table": {
			caller:      adminCaller,
			id:          fooId,
			role:        testRole,
			expectedErr: campaign.ErrInvalid,
		},
		"a missing campaign can't be added to": {
			caller:      adminCaller,
			id:          missingId,
			role:        campaign.RoleMember,
			expectedErr: campaign.ErrNotFound,
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			store.seedCampaign(fooCampaign)
			store.seedCampaign(bazCampaign)
			store.seedUser(fooUser)
			for _, r := range test.held {
				store.seedMember(test.id, r, fooUser)
			}
			s := newTestService(t, store)

			err := s.SetRole(t.Context(), test.caller, test.id, fooUser, test.role)
			if !errors.Is(err, test.expectedErr) {
				t.Fatalf("expected: %v; received: %v", test.expectedErr, err)
			}
			if test.expectedErr != nil {
				test.expectedHeld = test.held
			}
			if received := store.holds(test.id, fooUser); !slices.Equal(test.expectedHeld, received) {
				t.Errorf("expected: %v held; received: %v", test.expectedHeld, received)
			}
			if !slices.Equal(test.expectedWrites, store.writes) {
				t.Errorf("expected: %q; received: %q", test.expectedWrites, store.writes)
			}
		})
	}
}

func TestServiceSetRoleRefusesDuplicateGrants(t *testing.T) {
	store := newFakeStore()
	store.seedCampaign(fooCampaign)
	store.grants = append(store.grants,
		campaign.Grant{Campaign: fooId, Role: campaign.RoleMember, Permissions: memberPermissions})
	store.seedUser(fooUser)
	s := newTestService(t, store)

	err := s.SetRole(t.Context(), officerOf(fooId), fooId, fooUser, campaign.RoleMember)
	if !errors.Is(err, campaign.ErrInconsistent) {
		t.Errorf("expected: %v; received: %v", campaign.ErrInconsistent, err)
	}
	if received := store.holds(fooId, fooUser); len(received) != 0 {
		t.Errorf("expected: no roles held; received: %v", received)
	}
}

func TestServiceRemoveMember(t *testing.T) {
	cases := map[string]struct {
		caller      campaign.Caller
		id          campaign.Id
		held        []campaign.Role
		expectedErr error
	}{
		"an officer removes someone from every role they hold": {
			caller: officerOf(fooId),
			id:     fooId,
			held:   []campaign.Role{campaign.RoleMember, campaign.RoleOfficer},
		},
		"removing someone who isn't in the campaign is fine": {
			caller: officerOf(fooId),
			id:     fooId,
		},
		"an admin removes someone from a retired campaign": {
			caller: adminCaller,
			id:     bazId,
			held:   []campaign.Role{campaign.RoleMember},
		},
		"a member can't remove people": {
			caller:      memberOf(fooId),
			id:          fooId,
			held:        []campaign.Role{campaign.RoleMember},
			expectedErr: campaign.ErrForbidden,
		},
		"a missing campaign has nobody to remove": {
			caller:      adminCaller,
			id:          missingId,
			expectedErr: campaign.ErrNotFound,
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			store.seedCampaign(fooCampaign)
			store.seedCampaign(bazCampaign)
			store.seedUser(fooUser)
			store.seedUser(barUser)
			for _, r := range test.held {
				store.seedMember(test.id, r, fooUser)
			}
			store.seedMember(fooId, campaign.RoleMember, barUser)
			s := newTestService(t, store)

			err := s.RemoveMember(t.Context(), test.caller, test.id, fooUser)
			if !errors.Is(err, test.expectedErr) {
				t.Fatalf("expected: %v; received: %v", test.expectedErr, err)
			}
			var expectedHeld []campaign.Role
			if test.expectedErr != nil {
				expectedHeld = test.held
			}
			if received := store.holds(test.id, fooUser); !slices.Equal(expectedHeld, received) {
				t.Errorf("expected: %v held; received: %v", expectedHeld, received)
			}
			if received := store.holds(fooId, barUser); !slices.Equal([]campaign.Role{campaign.RoleMember}, received) {
				t.Errorf("expected: other members kept; received: %v", received)
			}
		})
	}
}

func TestServiceBan(t *testing.T) {
	cases := map[string]struct {
		caller      campaign.Caller
		user        campaign.UserId
		expectedErr error
	}{
		"an admin bans someone":             {caller: adminCaller, user: fooUser},
		"an officer can't ban anyone":       {caller: officerOf(fooId), user: fooUser, expectedErr: campaign.ErrForbidden},
		"a missing account can't be banned": {caller: adminCaller, user: missingId, expectedErr: campaign.ErrNotFound},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			store.seedCampaign(fooCampaign)
			store.seedUser(fooUser)
			store.seedMember(fooId, campaign.RoleMember, fooUser)
			s := newTestService(t, store)

			err := s.Ban(t.Context(), test.caller, test.user)
			if !errors.Is(err, test.expectedErr) {
				t.Fatalf("expected: %v; received: %v", test.expectedErr, err)
			}
			if expected := test.expectedErr == nil; store.deactivated[fooUser] != expected {
				t.Errorf("expected: deactivated %t; received: %t", expected, store.deactivated[fooUser])
			}
			if received := store.holds(fooId, fooUser); !slices.Equal([]campaign.Role{campaign.RoleMember}, received) {
				t.Errorf("expected: memberships kept; received: %v", received)
			}
		})
	}
}

func TestServiceUser(t *testing.T) {
	cases := map[string]struct {
		caller      campaign.Caller
		username    string
		expected    campaign.User
		expectedErr error
	}{
		"an admin looks someone up": {
			caller: adminCaller, username: "foo-user-name",
			expected: campaign.User{Id: fooUser, Username: "foo-user-name", Name: "Test foo-user"},
		},
		"an officer of any campaign looks someone up": {
			caller: officerOf(barId), username: "foo-user-name",
			expected: campaign.User{Id: fooUser, Username: "foo-user-name", Name: "Test foo-user"},
		},
		"the username is trimmed": {
			caller: adminCaller, username: " foo-user-name\n",
			expected: campaign.User{Id: fooUser, Username: "foo-user-name", Name: "Test foo-user"},
		},
		"a member who manages nothing may not": {
			caller: memberOf(fooId), username: "foo-user-name", expectedErr: campaign.ErrForbidden,
		},
		"someone with no campaigns may not": {
			caller: campaign.Caller{}, username: "foo-user-name", expectedErr: campaign.ErrForbidden,
		},
		"a username is required": {
			caller: adminCaller, username: " ", expectedErr: campaign.ErrInvalid,
		},
		"an unknown username isn't found": {
			caller: adminCaller, username: missingId, expectedErr: campaign.ErrNotFound,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			store.seedUser(fooUser)
			s := newTestService(t, store)
			received, err := s.User(t.Context(), tc.caller, tc.username)
			if !errors.Is(err, tc.expectedErr) {
				t.Fatalf("expected: %v; received: %v", tc.expectedErr, err)
			}
			if received != tc.expected {
				t.Errorf("expected: %v; received: %v", tc.expected, received)
			}
		})
	}
}
