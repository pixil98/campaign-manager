package campaign_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/pixil98/campaign-manager/internal/campaign"
)

// fakeStore keeps everything in memory, behaving as the Store contract says a
// real one does.
type fakeStore struct {
	campaigns   map[campaign.Id]campaign.Campaign
	grants      []campaign.Grant
	members     map[membership]bool
	users       map[campaign.UserId]campaign.User
	deactivated map[campaign.UserId]bool
	// failPutGrant, when set, is asked about each PutGrant before it's
	// carried out, and a non-nil error is returned instead.
	failPutGrant func(campaign.Grant) error
	// onCampaigns, when set, is called by Campaigns before it answers.
	onCampaigns func()
	// checkErr is what Check returns.
	checkErr error
	// writes records each write call, in order.
	writes []string
}

type membership struct {
	campaign campaign.Id
	role     campaign.Role
	user     campaign.UserId
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		campaigns:   make(map[campaign.Id]campaign.Campaign),
		members:     make(map[membership]bool),
		users:       make(map[campaign.UserId]campaign.User),
		deactivated: make(map[campaign.UserId]bool),
	}
}

// seedCampaign stores c with the grants it should have, as Create leaves it.
func (f *fakeStore) seedCampaign(c campaign.Campaign) {
	f.campaigns[c.Id] = c
	f.grants = append(f.grants, expectedGrants(c)...)
}

func (f *fakeStore) seedUser(id campaign.UserId) {
	f.users[id] = campaign.User{Id: id, Username: string(id) + "-name", Name: "Test " + string(id)}
}

func (f *fakeStore) seedMember(id campaign.Id, r campaign.Role, user campaign.UserId) {
	f.members[membership{campaign: id, role: r, user: user}] = true
}

// holds reports the roles user holds in campaign id, sorted.
func (f *fakeStore) holds(id campaign.Id, user campaign.UserId) []campaign.Role {
	var held []campaign.Role
	for m := range f.members {
		if m.campaign == id && m.user == user {
			held = append(held, m.role)
		}
	}
	slices.Sort(held)
	return held
}

// grantsFor returns campaign id's stored grants, as sortedGrants does.
func (f *fakeStore) grantsFor(id campaign.Id) []campaign.Grant {
	return sortedGrants(slices.DeleteFunc(slices.Clone(f.grants), func(g campaign.Grant) bool {
		return g.Campaign != id
	}))
}

func (f *fakeStore) CreateCampaign(_ context.Context, c campaign.Campaign) error {
	f.writes = append(f.writes, fmt.Sprintf("create campaign %s", c.Id))
	if _, ok := f.campaigns[c.Id]; ok {
		return fmt.Errorf("campaign %q: %w", c.Id, campaign.ErrExists)
	}
	f.campaigns[c.Id] = c
	return nil
}

func (f *fakeStore) UpdateCampaign(_ context.Context, c campaign.Campaign) error {
	f.writes = append(f.writes, fmt.Sprintf("update campaign %s to %s", c.Id, c.State))
	if _, ok := f.campaigns[c.Id]; !ok {
		return fmt.Errorf("campaign %q: %w", c.Id, campaign.ErrNotFound)
	}
	f.campaigns[c.Id] = c
	return nil
}

func (f *fakeStore) Campaign(_ context.Context, id campaign.Id) (campaign.Campaign, error) {
	c, ok := f.campaigns[id]
	if !ok {
		return campaign.Campaign{}, fmt.Errorf("campaign %q: %w", id, campaign.ErrNotFound)
	}
	return c, nil
}

func (f *fakeStore) Campaigns(_ context.Context) ([]campaign.Campaign, error) {
	if f.onCampaigns != nil {
		f.onCampaigns()
	}
	return slices.Collect(maps.Values(f.campaigns)), nil
}

func (f *fakeStore) Grants(_ context.Context) ([]campaign.Grant, error) {
	grants := make([]campaign.Grant, 0, len(f.grants))
	for _, g := range f.grants {
		g.Permissions = slices.Clone(g.Permissions)
		grants = append(grants, g)
	}
	return grants, nil
}

func (f *fakeStore) PutGrant(_ context.Context, g campaign.Grant) error {
	f.writes = append(f.writes, fmt.Sprintf("put grant %s %s %v", g.Campaign, g.Role, g.Permissions))
	if f.failPutGrant != nil {
		if err := f.failPutGrant(g); err != nil {
			return err
		}
	}
	found := false
	for i := range f.grants {
		if f.grants[i].Campaign == g.Campaign && f.grants[i].Role == g.Role {
			f.grants[i].Permissions = slices.Clone(g.Permissions)
			found = true
		}
	}
	if found {
		return nil
	}
	if _, ok := f.campaigns[g.Campaign]; !ok {
		return fmt.Errorf("campaign %q: %w", g.Campaign, campaign.ErrNotFound)
	}
	g.Permissions = slices.Clone(g.Permissions)
	f.grants = append(f.grants, g)
	return nil
}

func (f *fakeStore) Members(_ context.Context, id campaign.Id) ([]campaign.Member, error) {
	if _, ok := f.campaigns[id]; !ok {
		return nil, fmt.Errorf("campaign %q: %w", id, campaign.ErrNotFound)
	}
	var members []campaign.Member
	for m := range f.members {
		if m.campaign == id {
			members = append(members, campaign.Member{User: f.users[m.user], Role: m.role})
		}
	}
	return members, nil
}

func (f *fakeStore) AddMember(_ context.Context, id campaign.Id, r campaign.Role, user campaign.UserId) error {
	f.writes = append(f.writes, fmt.Sprintf("add %s to %s as %s", user, id, r))
	if _, ok := f.users[user]; !ok {
		return fmt.Errorf("user %q: %w", user, campaign.ErrNotFound)
	}
	n := f.countGrants(id, r)
	if n == 0 {
		return fmt.Errorf("campaign %q, role %q: %w", id, r, campaign.ErrNotFound)
	}
	if n > 1 {
		return fmt.Errorf("campaign %q, role %q: %d grants: %w", id, r, n, campaign.ErrInconsistent)
	}
	f.members[membership{campaign: id, role: r, user: user}] = true
	return nil
}

func (f *fakeStore) RemoveMember(_ context.Context, id campaign.Id, r campaign.Role, user campaign.UserId) error {
	f.writes = append(f.writes, fmt.Sprintf("remove %s from %s as %s", user, id, r))
	delete(f.members, membership{campaign: id, role: r, user: user})
	return nil
}

func (f *fakeStore) Deactivate(_ context.Context, user campaign.UserId) error {
	f.writes = append(f.writes, fmt.Sprintf("deactivate %s", user))
	if _, ok := f.users[user]; !ok {
		return fmt.Errorf("user %q: %w", user, campaign.ErrNotFound)
	}
	f.deactivated[user] = true
	return nil
}

func (f *fakeStore) User(_ context.Context, username string) (campaign.User, error) {
	for _, u := range f.users {
		if u.Username == username {
			return u, nil
		}
	}
	return campaign.User{}, fmt.Errorf("user %q: %w", username, campaign.ErrNotFound)
}

func (f *fakeStore) Check(_ context.Context) error {
	return f.checkErr
}

func (f *fakeStore) countGrants(id campaign.Id, r campaign.Role) int {
	n := 0
	for _, g := range f.grants {
		if g.Campaign == id && g.Role == r {
			n++
		}
	}
	return n
}

// The role table, sorted, as the tests expect it.
var (
	officerPermissions = []campaign.Permission{
		campaign.PermissionManage, campaign.PermissionRead, campaign.PermissionWrite,
	}
	memberPermissions = []campaign.Permission{campaign.PermissionRead, campaign.PermissionWrite}
)

// expectedGrants is what the role table says c's grants are, as sortedGrants
// returns them.
func expectedGrants(c campaign.Campaign) []campaign.Grant {
	member, officer := memberPermissions, officerPermissions
	if c.State != campaign.StateActive {
		member, officer = nil, nil
	}
	return []campaign.Grant{
		{Campaign: c.Id, Role: campaign.RoleMember, Permissions: member},
		{Campaign: c.Id, Role: campaign.RoleOfficer, Permissions: officer},
	}
}

// sortedGrants returns grants sorted by role, then permissions, each with
// its permissions sorted.
func sortedGrants(grants []campaign.Grant) []campaign.Grant {
	sorted := make([]campaign.Grant, 0, len(grants))
	for _, g := range grants {
		g.Permissions = slices.Sorted(slices.Values(g.Permissions))
		sorted = append(sorted, g)
	}
	slices.SortFunc(sorted, func(a, b campaign.Grant) int {
		return cmp.Or(cmp.Compare(a.Role, b.Role), slices.Compare(a.Permissions, b.Permissions))
	})
	return sorted
}

var errTest = errors.New("test failure")

func newTestService(t *testing.T, store campaign.Store) *campaign.Service {
	t.Helper()
	s, err := campaign.NewService(store)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return s
}

var adminCaller = campaign.Caller{Admin: true}

func officerOf(id campaign.Id) campaign.Caller {
	return campaign.Caller{Permissions: map[campaign.Id][]campaign.Permission{id: officerPermissions}}
}

func memberOf(id campaign.Id) campaign.Caller {
	return campaign.Caller{Permissions: map[campaign.Id][]campaign.Permission{id: memberPermissions}}
}
