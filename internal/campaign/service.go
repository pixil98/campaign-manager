package campaign

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

var (
	// ErrForbidden means the caller may not do what they asked.
	ErrForbidden = errors.New("forbidden")
	// ErrRetired means a campaign has been retired, so nobody can join it.
	ErrRetired = errors.New("campaign is retired")
	// ErrInvalid means a name or role isn't one campaign-manager accepts.
	ErrInvalid = errors.New("invalid")
)

// maxNameLength is the longest display name, in characters.
const maxNameLength = 200

// Service carries out campaign-manager's operations, and decides who may do
// each.
//
// Writes to campaigns and grants happen one at a time: [Service.Create],
// [Service.Retire] and [Service.Converge] wait for each other, so a cleanup
// pass can't put back permissions a retire has just taken away. That holds
// within one Service only, so only one may write to a Store at a time.
type Service struct {
	store Store
	// writes holds a token while campaigns or grants are being written.
	writes chan struct{}
}

// NewService returns a Service that keeps its data in store.
func NewService(store Store) (*Service, error) {
	if store == nil {
		return nil, errors.New("store is required")
	}
	return &Service{store: store, writes: make(chan struct{}, 1)}, nil
}

// Create starts an active campaign named name, with a new Id, a grant for
// every role and no members. Only admins may. If a grant can't be stored,
// the campaign is left without it, and [Service.Converge] adds it.
func (s *Service) Create(ctx context.Context, caller Caller, name string) (Campaign, error) {
	if !caller.Admin {
		return Campaign{}, fmt.Errorf("creating a campaign: %w", ErrForbidden)
	}
	name = strings.TrimSpace(name)
	if err := validateName(name); err != nil {
		return Campaign{}, err
	}
	if err := s.lock(ctx); err != nil {
		return Campaign{}, err
	}
	defer s.unlock()

	c := Campaign{Id: newId(), Name: name, State: StateActive}
	if err := s.store.CreateCampaign(ctx, c); err != nil {
		return Campaign{}, fmt.Errorf("creating campaign %q: %w", c.Id, err)
	}
	if err := s.putGrants(ctx, c); err != nil {
		return Campaign{}, fmt.Errorf("creating campaign %q: %w", c.Id, err)
	}
	return c, nil
}

// Campaigns returns the campaigns caller can see, by name: every campaign
// for an admin, and otherwise those the caller holds a permission in.
func (s *Service) Campaigns(ctx context.Context, caller Caller) ([]Campaign, error) {
	campaigns, err := s.store.Campaigns(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing campaigns: %w", err)
	}
	campaigns = slices.DeleteFunc(campaigns, func(c Campaign) bool { return !caller.canSee(c.Id) })
	slices.SortFunc(campaigns, func(a, b Campaign) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Id, b.Id))
	})
	return campaigns, nil
}

// Retire ends campaign id: its roles stop granting anything, and its members
// are kept. Only admins may. If the grants can't all be emptied, the
// campaign is still retired, and [Service.Converge] empties them.
func (s *Service) Retire(ctx context.Context, caller Caller, id Id) error {
	if !caller.Admin {
		return fmt.Errorf("retiring campaign %q: %w", id, ErrForbidden)
	}
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()

	c, err := s.store.Campaign(ctx, id)
	if err != nil {
		return fmt.Errorf("retiring campaign %q: %w", id, err)
	}
	// The state goes first: if emptying the grants then fails, the cleanup
	// pass finishes the job instead of undoing it.
	c.State = StateRetired
	if err := s.store.UpdateCampaign(ctx, c); err != nil {
		return fmt.Errorf("retiring campaign %q: %w", id, err)
	}
	if err := s.putGrants(ctx, c); err != nil {
		return fmt.Errorf("retiring campaign %q: %w", id, err)
	}
	return nil
}

// Members returns who holds which role in campaign id, by username. Admins
// and whoever may manage the campaign may ask.
func (s *Service) Members(ctx context.Context, caller Caller, id Id) ([]Member, error) {
	if !caller.CanManage(id) {
		return nil, fmt.Errorf("listing members of campaign %q: %w", id, ErrForbidden)
	}
	members, err := s.store.Members(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("listing members of campaign %q: %w", id, err)
	}
	slices.SortFunc(members, func(a, b Member) int {
		return cmp.Or(cmp.Compare(a.User.Username, b.User.Username), cmp.Compare(a.Role, b.Role))
	})
	return members, nil
}

// SetRole gives user role r in campaign id, adding them to it if they aren't
// in it. Any other role they hold there is taken away first, so a failure
// part way leaves them with less access, not more. Admins and whoever may
// manage the campaign may, while it's active.
func (s *Service) SetRole(ctx context.Context, caller Caller, id Id, user UserId, r Role) error {
	if !r.valid() {
		return fmt.Errorf("role %q: %w", r, ErrInvalid)
	}
	if !caller.CanManage(id) {
		return fmt.Errorf("changing members of campaign %q: %w", id, ErrForbidden)
	}
	c, err := s.store.Campaign(ctx, id)
	if err != nil {
		return fmt.Errorf("changing members of campaign %q: %w", id, err)
	}
	if c.State != StateActive {
		return fmt.Errorf("changing members of campaign %q: %w", id, ErrRetired)
	}
	held, err := s.rolesOf(ctx, id, user)
	if err != nil {
		return err
	}
	holds := slices.Contains(held, r)
	if err := s.takeRoles(ctx, id, user, slices.DeleteFunc(held, func(h Role) bool { return h == r })); err != nil {
		return err
	}
	if holds {
		return nil
	}
	if err := s.store.AddMember(ctx, id, r, user); err != nil {
		return fmt.Errorf("giving %q role %q in campaign %q: %w", user, r, id, err)
	}
	return nil
}

// RemoveMember takes every role user holds in campaign id away. Removing
// someone who isn't in it changes nothing. Admins and whoever may manage the
// campaign may, retired or not.
func (s *Service) RemoveMember(ctx context.Context, caller Caller, id Id, user UserId) error {
	if !caller.CanManage(id) {
		return fmt.Errorf("changing members of campaign %q: %w", id, ErrForbidden)
	}
	held, err := s.rolesOf(ctx, id, user)
	if err != nil {
		return err
	}
	return s.takeRoles(ctx, id, user, held)
}

// User returns the account of the person who logs in as username, so they
// can be given a role. Admins and whoever may manage a campaign may look
// people up.
func (s *Service) User(ctx context.Context, caller Caller, username string) (User, error) {
	if !caller.managesAny() {
		return User{}, fmt.Errorf("looking up %q: %w", username, ErrForbidden)
	}
	username = strings.TrimSpace(username)
	if username == "" {
		return User{}, fmt.Errorf("a username is required: %w", ErrInvalid)
	}
	u, err := s.store.User(ctx, username)
	if err != nil {
		return User{}, fmt.Errorf("looking up %q: %w", username, err)
	}
	return u, nil
}

// Ban deactivates user's account, which ends their sessions and tokens in
// every app. Their memberships are kept. Only admins may, since it reaches
// every campaign the person is in.
func (s *Service) Ban(ctx context.Context, caller Caller, user UserId) error {
	if !caller.Admin {
		return fmt.Errorf("banning %q: %w", user, ErrForbidden)
	}
	if err := s.store.Deactivate(ctx, user); err != nil {
		return fmt.Errorf("banning %q: %w", user, err)
	}
	return nil
}

// rolesOf returns the roles user holds in campaign id.
func (s *Service) rolesOf(ctx context.Context, id Id, user UserId) ([]Role, error) {
	members, err := s.store.Members(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("listing members of campaign %q: %w", id, err)
	}
	var held []Role
	for _, m := range members {
		if m.User.Id == user {
			held = append(held, m.Role)
		}
	}
	return held, nil
}

// takeRoles takes every role in taken, in campaign id, away from user.
func (s *Service) takeRoles(ctx context.Context, id Id, user UserId, taken []Role) error {
	for _, r := range taken {
		if err := s.store.RemoveMember(ctx, id, r, user); err != nil {
			return fmt.Errorf("taking role %q in campaign %q from %q: %w", r, id, user, err)
		}
	}
	return nil
}

// putGrants stores what every role should grant in c.
func (s *Service) putGrants(ctx context.Context, c Campaign) error {
	for _, g := range c.grants() {
		if err := s.store.PutGrant(ctx, g); err != nil {
			return fmt.Errorf("storing the %q grant: %w", g.Role, err)
		}
	}
	return nil
}

// lock waits until no other write to campaigns or grants is in progress, or
// ctx is done.
func (s *Service) lock(ctx context.Context) error {
	select {
	case s.writes <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for another write: %w", ctx.Err())
	}
}

func (s *Service) unlock() {
	<-s.writes
}

func validateName(name string) error {
	if name == "" {
		return fmt.Errorf("name is required: %w", ErrInvalid)
	}
	if n := utf8.RuneCountInString(name); n > maxNameLength {
		return fmt.Errorf("name (%d characters) is longer than %d: %w", n, maxNameLength, ErrInvalid)
	}
	return nil
}
