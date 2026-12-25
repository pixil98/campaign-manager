package campaign

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// ErrInconsistent means stored data breaks a rule only campaign-manager
// keeps, such as one grant per campaign and role.
var ErrInconsistent = errors.New("inconsistent campaign data")

// Converge makes every stored grant match what the role table and its
// campaign's state say it should be, and stores any grant a campaign lacks,
// such as one a failed create left out. It changes grants in place and
// deletes nothing.
//
// It reports what it can't safely fix as errors wrapping [ErrInconsistent],
// after fixing what it can:
//   - a grant whose campaign is missing: its permissions are emptied
//   - a grant for a role not in the role table: its permissions are emptied
//   - more than one grant for the same campaign and role: all get the
//     permissions they should have, and which to add members to is unclear
//
// It carries on past a failed write, and returns every problem and failure
// joined.
func (s *Service) Converge(ctx context.Context) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()

	campaigns, err := s.store.Campaigns(ctx)
	if err != nil {
		return fmt.Errorf("listing campaigns: %w", err)
	}
	grants, err := s.store.Grants(ctx)
	if err != nil {
		return fmt.Errorf("listing grants: %w", err)
	}

	stored := make(map[grantKey][]Grant)
	for _, g := range grants {
		k := grantKey{campaign: g.Campaign, role: g.Role}
		stored[k] = append(stored[k], g)
	}
	wanted := make(map[grantKey]Grant)
	exists := make(map[Id]bool)
	for _, c := range campaigns {
		exists[c.Id] = true
		for _, r := range roles() {
			wanted[grantKey{campaign: c.Id, role: r}] = c.grant(r)
		}
	}

	var errs []error
	for k := range stored {
		if _, ok := wanted[k]; ok {
			continue
		}
		// A grant nothing should have: it should grant nothing.
		wanted[k] = Grant{Campaign: k.campaign, Role: k.role}
		if !exists[k.campaign] {
			errs = append(errs, fmt.Errorf("%s: its campaign is missing: %w", k, ErrInconsistent))
			continue
		}
		errs = append(errs, fmt.Errorf("%s: the role isn't in the role table: %w", k, ErrInconsistent))
	}

	for _, k := range slices.SortedFunc(maps.Keys(wanted), grantKey.compare) {
		want, have := wanted[k], stored[k]
		if len(have) > 1 {
			errs = append(errs, fmt.Errorf("%s: %d grants: %w", k, len(have), ErrInconsistent))
		}
		if len(have) > 0 && !slices.ContainsFunc(have, func(g Grant) bool {
			return !samePermissions(g.Permissions, want.Permissions)
		}) {
			continue
		}
		if err := s.store.PutGrant(ctx, want); err != nil {
			errs = append(errs, fmt.Errorf("%s: storing it: %w", k, err))
		}
	}
	return errors.Join(errs...)
}

// grantKey is what a grant is for. There should be one grant for each.
type grantKey struct {
	campaign Id
	role     Role
}

func (k grantKey) String() string {
	return fmt.Sprintf("campaign %q, role %q", k.campaign, k.role)
}

func (k grantKey) compare(other grantKey) int {
	return cmp.Or(cmp.Compare(k.campaign, other.campaign), cmp.Compare(k.role, other.role))
}
