package campaign

import (
	"maps"
	"slices"
)

// Role is what someone is in a campaign. Only campaign-manager knows about
// roles: the apps see the permissions they grant.
type Role string

const (
	// RoleOfficer is a campaign's organizing committee.
	RoleOfficer Role = "officer"
	// RoleMember is someone recruited to a campaign.
	RoleMember Role = "member"
)

// Permission is something a role lets its holders do in a campaign. What each
// one allows is up to each app.
type Permission string

const (
	// PermissionRead is seeing a campaign's map and wiki space.
	PermissionRead Permission = "read"
	// PermissionWrite is editing them.
	PermissionWrite Permission = "write"
	// PermissionManage is changing who is in a campaign, and in what role.
	PermissionManage Permission = "manage"
)

// roleTable is what each role grants in an active campaign. Changing it
// changes stored grants at the next [Service.Converge].
func roleTable() map[Role][]Permission {
	return map[Role][]Permission{
		RoleOfficer: {PermissionRead, PermissionWrite, PermissionManage},
		RoleMember:  {PermissionRead, PermissionWrite},
	}
}

// roles returns every role in the role table, sorted.
func roles() []Role {
	return slices.Sorted(maps.Keys(roleTable()))
}

func (r Role) valid() bool {
	_, ok := roleTable()[r]
	return ok
}

// permissions returns what r grants in an active campaign: nothing for a role
// not in the table.
func (r Role) permissions() []Permission {
	return roleTable()[r]
}

// samePermissions reports whether a and b hold the same permissions, in any
// order.
func samePermissions(a, b []Permission) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}
