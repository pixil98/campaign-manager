package authentik

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/pixil98/campaign-manager/internal/campaign"
)

// recordKey is the attribute campaign-manager keeps its record under. Having
// it marks a group as one campaign-manager owns.
const recordKey = "campaign_manager"

// kind is what a group campaign-manager owns is for.
type kind string

const (
	// kindCampaign is a campaign's own group. It never has members.
	kindCampaign kind = "campaign"
	// kindRole is a group for one role in a campaign. Its members hold it.
	kindRole kind = "role"
)

// record is what campaign-manager keeps in a group's attributes. authentik's
// scope mappings read the role records' permissions.
type record struct {
	Kind     kind        `json:"kind"`
	Campaign campaign.Id `json:"campaign"`
	// Name and State are a campaign record's.
	Name  string         `json:"name,omitzero"`
	State campaign.State `json:"state,omitzero"`
	// Role and Permissions are a role record's. Permissions is never nil
	// in one, so it's always written, as [] when there are none.
	Role        campaign.Role         `json:"role,omitzero"`
	Permissions []campaign.Permission `json:"permissions,omitzero"`
}

func campaignRecord(c campaign.Campaign) record {
	return record{Kind: kindCampaign, Campaign: c.Id, Name: c.Name, State: c.State}
}

func roleRecord(g campaign.Grant) record {
	return record{
		Kind:        kindRole,
		Campaign:    g.Campaign,
		Role:        g.Role,
		Permissions: append([]campaign.Permission{}, g.Permissions...),
	}
}

// parseRecord reads the record stored under recordKey.
func parseRecord(raw any) (record, error) {
	// raw was decoded from JSON, so it encodes.
	b, _ := json.Marshal(raw)
	var r record
	if err := json.Unmarshal(b, &r); err != nil {
		return record{}, err
	}
	switch r.Kind {
	case kindCampaign:
		if r.Campaign == "" {
			return record{}, errors.New("a campaign record with no campaign")
		}
	case kindRole:
		if r.Campaign == "" || r.Role == "" {
			return record{}, errors.New("a role record needs a campaign and a role")
		}
	default:
		return record{}, fmt.Errorf("unknown kind %q", r.Kind)
	}
	return r, nil
}

func (r record) campaign() campaign.Campaign {
	return campaign.Campaign{Id: r.Campaign, Name: r.Name, State: r.State}
}

func (r record) grant() campaign.Grant {
	return campaign.Grant{Campaign: r.Campaign, Role: r.Role, Permissions: r.Permissions}
}

// group is a group campaign-manager owns.
type group struct {
	pk   string
	name string
	// attributes are all of the group's attributes, record included.
	attributes map[string]any
	record     record
	// err is why record couldn't be read. The group is then left alone,
	// and Check reports it.
	err error
}

// withRecord returns g's attributes with r as its record. authentik replaces
// a group's attributes whole, so the rest have to be written back too.
func (g group) withRecord(r record) map[string]any {
	attributes := maps.Clone(g.attributes)
	if attributes == nil {
		attributes = make(map[string]any)
	}
	attributes[recordKey] = r
	return attributes
}

// groups are the groups campaign-manager owns. Its lookups skip any whose
// record couldn't be read.
type groups []group

// campaign returns campaign id's own group.
func (gs groups) campaign(id campaign.Id) (group, bool) {
	for _, g := range gs {
		if g.err == nil && g.record.Kind == kindCampaign && g.record.Campaign == id {
			return g, true
		}
	}
	return group{}, false
}

// roles returns campaign id's role groups.
func (gs groups) roles(id campaign.Id) groups {
	var roles groups
	for _, g := range gs {
		if g.err == nil && g.record.Kind == kindRole && g.record.Campaign == id {
			roles = append(roles, g)
		}
	}
	return roles
}

// role returns every group for role r in campaign id. There should be one.
func (gs groups) role(id campaign.Id, r campaign.Role) groups {
	var role groups
	for _, g := range gs.roles(id) {
		if g.record.Role == r {
			role = append(role, g)
		}
	}
	return role
}
