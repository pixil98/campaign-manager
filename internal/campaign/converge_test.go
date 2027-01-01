package campaign_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/pixil98/campaign-manager/internal/campaign"
)

func TestServiceConverge(t *testing.T) {
	read := []campaign.Permission{campaign.PermissionRead}
	retired := campaign.Campaign{Id: fooId, Name: "Foo", State: campaign.StateRetired}
	cases := map[string]struct {
		campaigns      []campaign.Campaign
		grants         []campaign.Grant
		expected       []campaign.Grant
		expectedErr    error
		expectedWrites int
	}{
		"grants that match the role table are left alone": {
			campaigns: []campaign.Campaign{fooCampaign},
			grants:    expectedGrants(fooCampaign),
			expected:  expectedGrants(fooCampaign),
		},
		"a grant the role table has changed is rewritten": {
			campaigns: []campaign.Campaign{fooCampaign},
			grants: []campaign.Grant{
				{Campaign: fooId, Role: campaign.RoleMember, Permissions: memberPermissions},
				{Campaign: fooId, Role: campaign.RoleOfficer, Permissions: read},
			},
			expected:       expectedGrants(fooCampaign),
			expectedWrites: 1,
		},
		"permissions in another order still match": {
			campaigns: []campaign.Campaign{fooCampaign},
			grants: []campaign.Grant{
				{Campaign: fooId, Role: campaign.RoleMember, Permissions: []campaign.Permission{
					campaign.PermissionWrite, campaign.PermissionRead,
				}},
				{Campaign: fooId, Role: campaign.RoleOfficer, Permissions: []campaign.Permission{
					campaign.PermissionWrite, campaign.PermissionRead, campaign.PermissionManage,
				}},
			},
			expected: expectedGrants(fooCampaign),
		},
		"a grant a campaign lacks is stored": {
			campaigns:      []campaign.Campaign{fooCampaign},
			grants:         expectedGrants(fooCampaign)[1:],
			expected:       expectedGrants(fooCampaign),
			expectedWrites: 1,
		},
		"a retired campaign's grants are emptied": {
			campaigns:      []campaign.Campaign{retired},
			grants:         expectedGrants(fooCampaign),
			expected:       expectedGrants(retired),
			expectedWrites: 2,
		},
		"a grant whose campaign is missing is emptied and reported": {
			grants:         []campaign.Grant{{Campaign: fooId, Role: campaign.RoleOfficer, Permissions: officerPermissions}},
			expected:       []campaign.Grant{{Campaign: fooId, Role: campaign.RoleOfficer}},
			expectedErr:    campaign.ErrInconsistent,
			expectedWrites: 1,
		},
		"a grant for a role not in the role table is emptied and reported": {
			campaigns: []campaign.Campaign{fooCampaign},
			grants: append(expectedGrants(fooCampaign),
				campaign.Grant{Campaign: fooId, Role: testRole, Permissions: officerPermissions}),
			expected:       append(expectedGrants(fooCampaign), campaign.Grant{Campaign: fooId, Role: testRole}),
			expectedErr:    campaign.ErrInconsistent,
			expectedWrites: 1,
		},
		"two grants for one role are both fixed and reported": {
			campaigns: []campaign.Campaign{fooCampaign},
			grants: append(expectedGrants(fooCampaign),
				campaign.Grant{Campaign: fooId, Role: campaign.RoleMember, Permissions: officerPermissions}),
			expected: append(expectedGrants(fooCampaign),
				campaign.Grant{Campaign: fooId, Role: campaign.RoleMember, Permissions: memberPermissions}),
			expectedErr:    campaign.ErrInconsistent,
			expectedWrites: 1,
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			for _, c := range test.campaigns {
				store.campaigns[c.Id] = c
			}
			store.grants = test.grants
			s := newTestService(t, store)

			if err := s.Converge(t.Context()); !errors.Is(err, test.expectedErr) {
				t.Errorf("expected: %v; received: %v", test.expectedErr, err)
			}
			expected := sortedGrants(test.expected)
			if received := sortedGrants(store.grants); !reflect.DeepEqual(expected, received) {
				t.Errorf("expected: %v; received: %v", expected, received)
			}
			if len(store.writes) != test.expectedWrites {
				t.Errorf("expected: %d writes; received: %q", test.expectedWrites, store.writes)
			}
		})
	}
}

func TestServiceConvergeCarriesOnPastAFailedWrite(t *testing.T) {
	store := newFakeStore()
	store.campaigns[fooId] = fooCampaign
	store.campaigns[barId] = barCampaign
	store.failPutGrant = func(g campaign.Grant) error {
		if g.Campaign == barId {
			return errTest
		}
		return nil
	}
	s := newTestService(t, store)

	err := s.Converge(t.Context())
	if !errors.Is(err, errTest) {
		t.Errorf("expected: %v; received: %v", errTest, err)
	}
	if errors.Is(err, campaign.ErrInconsistent) {
		t.Errorf("expected: a failure, not inconsistent data; received: %v", err)
	}
	if expected, received := expectedGrants(fooCampaign), store.grantsFor(fooId); !reflect.DeepEqual(expected, received) {
		t.Errorf("expected: %v; received: %v", expected, received)
	}
}

func TestServiceConvergeReportsWhatTheStoreChecks(t *testing.T) {
	store := newFakeStore()
	store.campaigns[fooId] = fooCampaign
	store.checkErr = fmt.Errorf("test check: %w", campaign.ErrInconsistent)
	s := newTestService(t, store)

	if err := s.Converge(t.Context()); !errors.Is(err, campaign.ErrInconsistent) {
		t.Errorf("expected: %v; received: %v", campaign.ErrInconsistent, err)
	}
	if expected, received := expectedGrants(fooCampaign), store.grantsFor(fooId); !reflect.DeepEqual(expected, received) {
		t.Errorf("expected: the grants still fixed, %v; received: %v", expected, received)
	}
}

func TestServiceRetireWaitsForConverge(t *testing.T) {
	store := newFakeStore()
	store.seedCampaign(fooCampaign)
	inPass, release := make(chan struct{}), make(chan struct{})
	store.onCampaigns = func() {
		close(inPass)
		<-release
	}
	s := newTestService(t, store)

	done := make(chan error, 1)
	go func() { done <- s.Converge(t.Context()) }()
	<-inPass

	// The pass holds the lock, so the only way out for Retire is its context.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Retire(ctx, adminCaller, fooId); !errors.Is(err, context.Canceled) {
		t.Errorf("expected: %v; received: %v", context.Canceled, err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	if len(store.writes) != 0 {
		t.Errorf("expected: no writes; received: %q", store.writes)
	}
	store.onCampaigns = nil
	if err := s.Retire(t.Context(), adminCaller, fooId); err != nil {
		t.Errorf("expected: Retire to go ahead after the pass; received: %v", err)
	}
}
