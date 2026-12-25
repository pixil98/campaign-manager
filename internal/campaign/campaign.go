package campaign

import "crypto/rand"

// Id identifies a campaign. campaign-manager generates it, so it can't name
// the employer: a campaign's existence is itself sensitive, and its Id appears
// in group names, wiki paths and URLs.
type Id string

// State is where a campaign is in its life.
type State string

const (
	// StateActive is a campaign in progress. Its roles grant their permissions.
	StateActive State = "active"
	// StateRetired is a campaign that has ended. Its roles grant nothing, and
	// its members are kept.
	StateRetired State = "retired"
)

// Campaign is an organizing drive.
type Campaign struct {
	// Id is generated when the campaign is created, and never changes.
	Id Id
	// Name is the display name. It's kept only in the campaign's own record,
	// never in a grant or anything else derived from the campaign.
	Name string
	// State says whether the campaign's roles grant anything.
	State State
}

// grant returns what r should grant in c: the role table's permissions while
// c is active, and none in any other state or for a role not in the table.
func (c Campaign) grant(r Role) Grant {
	g := Grant{Campaign: c.Id, Role: r}
	if c.State == StateActive {
		g.Permissions = r.permissions()
	}
	return g
}

// Grant is what one role grants in one campaign, stored where the apps read
// it. It's derived from the role table and the campaign's state, and
// [Service.Converge] fixes stored grants that differ.
type Grant struct {
	// Campaign is the campaign the grant is in.
	Campaign Id
	// Role is the role the grant is for.
	Role Role
	// Permissions are what holders of Role may do in Campaign, in no
	// particular order.
	Permissions []Permission
}

const (
	idLength   = 8
	idAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	// idByteLimit is the largest multiple of len(idAlphabet) a byte can hold.
	// Bytes from it up are drawn again, so every character is equally likely.
	idByteLimit = 256 - 256%len(idAlphabet)
)

// newId returns a random Id of lowercase letters and digits.
func newId() Id {
	id := make([]byte, 0, idLength)
	var b [1]byte
	for len(id) < idLength {
		// crypto/rand.Read never returns an error: it crashes the program instead.
		_, _ = rand.Read(b[:])
		if int(b[0]) >= idByteLimit {
			continue
		}
		id = append(id, idAlphabet[int(b[0])%len(idAlphabet)])
	}
	return Id(id)
}
