package campaign

import (
	"context"
	"errors"
)

var (
	// ErrNotFound means a campaign, grant or account doesn't exist.
	ErrNotFound = errors.New("not found")
	// ErrExists means a campaign with that Id already exists.
	ErrExists = errors.New("already exists")
	// ErrInconsistent means stored data breaks a rule only campaign-manager
	// keeps, such as one grant per campaign and role.
	ErrInconsistent = errors.New("inconsistent campaign data")
)

// Store is where campaigns, their grants and their members are kept. Each
// method is one step, and nothing groups several into a transaction, so
// [Service] orders its writes so that a failure part way grants nothing that
// shouldn't be. Members are only ever added and removed one at a time.
//
// Slices a Store returns belong to the caller.
type Store interface {
	// CreateCampaign adds c, with no grants or members. It returns an error
	// wrapping [ErrExists] if a campaign with c's Id exists.
	CreateCampaign(ctx context.Context, c Campaign) error
	// UpdateCampaign replaces the stored campaign that has c's Id, keeping
	// its grants and members. It returns an error wrapping [ErrNotFound] if
	// there is none.
	UpdateCampaign(ctx context.Context, c Campaign) error
	// Campaign returns the campaign with Id id, or an error wrapping
	// [ErrNotFound].
	Campaign(ctx context.Context, id Id) (Campaign, error)
	// Campaigns returns every campaign, in no particular order.
	Campaigns(ctx context.Context) ([]Campaign, error)

	// Grants returns every stored grant, in no particular order. That
	// includes any whose campaign is missing, and any that repeat another's
	// campaign and role.
	Grants(ctx context.Context) ([]Grant, error)
	// PutGrant stores g's permissions for its campaign and role. It creates
	// the grant if there is none, and otherwise changes the permissions of
	// every grant stored for that campaign and role in place, never their
	// members. It returns an error wrapping [ErrNotFound] if it has to create
	// the grant and g's campaign doesn't exist.
	PutGrant(ctx context.Context, g Grant) error

	// Members returns everyone holding a role in campaign id, or an error
	// wrapping [ErrNotFound] if it doesn't exist. Someone holding two roles
	// is listed once for each.
	Members(ctx context.Context, id Id) ([]Member, error)
	// AddMember gives user role r in campaign id. Adding someone who already
	// holds it changes nothing. It returns an error wrapping [ErrNotFound] if
	// the user or the campaign's grant for r doesn't exist, and one wrapping
	// [ErrInconsistent] if more than one is stored, since which to add to is
	// unclear.
	AddMember(ctx context.Context, id Id, r Role, user UserId) error
	// RemoveMember takes role r in campaign id away from user, in every grant
	// stored for that campaign and role, so a duplicate can't leave them
	// with it. Removing someone who doesn't hold it changes nothing.
	RemoveMember(ctx context.Context, id Id, r Role, user UserId) error

	// User returns the account of the person who logs in as username, or an
	// error wrapping [ErrNotFound]. Services' accounts don't count.
	User(ctx context.Context, username string) (User, error)
	// Deactivate stops user's account working anywhere, ending its sessions
	// and tokens, and keeps its memberships. It returns an error wrapping
	// [ErrNotFound] if there's no such account.
	Deactivate(ctx context.Context, user UserId) error

	// Check reports stored data that breaks a rule of the Store's own, one
	// [Service] can't see because it's about how the Store keeps things, as
	// errors wrapping [ErrInconsistent]. It changes nothing.
	Check(ctx context.Context) error
}
