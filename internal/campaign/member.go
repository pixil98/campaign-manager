package campaign

import "slices"

// UserId identifies a person's account, as the [Store] knows it.
type UserId string

// User is a person's account.
type User struct {
	// Id identifies the account to the Store.
	Id UserId
	// Username is what the person logs in as.
	Username string
	// Name is the person's display name.
	Name string
}

// Member is someone holding a role in a campaign.
type Member struct {
	// User is the person's account.
	User User
	// Role is the role they hold.
	Role Role
}

// Caller is who is asking for an operation, as their token describes them
// now.
type Caller struct {
	// Admin is a global admin: they can create and retire campaigns, manage
	// every campaign's members, and ban people.
	Admin bool
	// Permissions are what the caller holds in each campaign.
	Permissions map[Id][]Permission
}

// canSee reports whether c may see campaign id.
func (c Caller) canSee(id Id) bool {
	return c.Admin || len(c.Permissions[id]) > 0
}

// CanManage reports whether c may change who is in campaign id.
func (c Caller) CanManage(id Id) bool {
	return c.Admin || slices.Contains(c.Permissions[id], PermissionManage)
}

// managesAny reports whether c may change who is in some campaign.
func (c Caller) managesAny() bool {
	for id := range c.Permissions {
		if c.CanManage(id) {
			return true
		}
	}
	return c.Admin
}
