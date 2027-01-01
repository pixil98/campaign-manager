package authentik

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"

	api "goauthentik.io/api/v3"

	"github.com/pixil98/campaign-manager/internal/campaign"
)

const (
	// baseGroup is the group every campaign's group sits under. Its name
	// also starts each of campaign-manager's group names.
	baseGroup = "campaigns"
	// pageSize is how many groups to ask for at a time.
	pageSize = 100
	// userAgent is what campaign-manager calls itself to authentik.
	userAgent = "campaign-manager"
)

var _ campaign.Store = (*Store)(nil)

// Store keeps campaigns in authentik groups. Each campaign has a group of its
// own under baseGroup, holding its record, and a group for each role under
// that, whose members hold the role. The records in the groups' attributes
// are what counts; names only have to be unique and readable.
type Store struct {
	api *api.APIClient
}

// NewStore returns a Store that calls the authentik at baseURL through
// client, which has to add campaign-manager's credentials to each request.
func NewStore(baseURL string, client *http.Client) (*Store, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parsing authentik's URL: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("authentik's URL %q needs a scheme and a host", baseURL)
	}
	if client == nil {
		return nil, errors.New("an HTTP client is required")
	}
	cfg := api.NewConfiguration()
	cfg.Scheme = u.Scheme
	cfg.Host = u.Host
	cfg.HTTPClient = client
	cfg.UserAgent = userAgent
	cfg.Servers = api.ServerConfigurations{{URL: path.Join("/", u.Path, "api/v3")}}
	return &Store{api: api.NewAPIClient(cfg)}, nil
}

// CreateCampaign makes c's group under the base group. It returns an error
// wrapping [campaign.ErrExists] if c's Id already has one.
func (s *Store) CreateCampaign(ctx context.Context, c campaign.Campaign) error {
	gs, err := s.groups(ctx)
	if err != nil {
		return err
	}
	if _, ok := gs.campaign(c.Id); ok {
		return fmt.Errorf("campaign %q: %w", c.Id, campaign.ErrExists)
	}
	base, err := s.baseGroup(ctx)
	if err != nil {
		return err
	}
	return s.create(ctx, campaignGroupName(c.Id), base, campaignRecord(c))
}

// UpdateCampaign rewrites the record on c's group, keeping the group's other
// attributes. It returns an error wrapping [campaign.ErrNotFound] if there's
// no group for c's Id.
func (s *Store) UpdateCampaign(ctx context.Context, c campaign.Campaign) error {
	gs, err := s.groups(ctx)
	if err != nil {
		return err
	}
	g, ok := gs.campaign(c.Id)
	if !ok {
		return fmt.Errorf("campaign %q: %w", c.Id, campaign.ErrNotFound)
	}
	return s.patch(ctx, g, campaignRecord(c))
}

// Campaign returns the campaign with Id id, or an error wrapping
// [campaign.ErrNotFound].
func (s *Store) Campaign(ctx context.Context, id campaign.Id) (campaign.Campaign, error) {
	gs, err := s.groups(ctx)
	if err != nil {
		return campaign.Campaign{}, err
	}
	g, ok := gs.campaign(id)
	if !ok {
		return campaign.Campaign{}, fmt.Errorf("campaign %q: %w", id, campaign.ErrNotFound)
	}
	return g.record.campaign(), nil
}

// Campaigns returns every campaign with a readable record.
func (s *Store) Campaigns(ctx context.Context) ([]campaign.Campaign, error) {
	gs, err := s.groups(ctx)
	if err != nil {
		return nil, err
	}
	var campaigns []campaign.Campaign
	for _, g := range gs {
		if g.err == nil && g.record.Kind == kindCampaign {
			campaigns = append(campaigns, g.record.campaign())
		}
	}
	return campaigns, nil
}

// Grants returns the grant recorded on each role group, duplicates and
// those whose campaign is missing included.
func (s *Store) Grants(ctx context.Context) ([]campaign.Grant, error) {
	gs, err := s.groups(ctx)
	if err != nil {
		return nil, err
	}
	var grants []campaign.Grant
	for _, g := range gs {
		if g.err == nil && g.record.Kind == kindRole {
			grants = append(grants, g.record.grant())
		}
	}
	return grants, nil
}

// PutGrant writes g's permissions to every group for its campaign and role,
// or makes the group under the campaign's group if there is none. It returns
// an error wrapping [campaign.ErrNotFound] if it has to make one and the
// campaign has no group.
func (s *Store) PutGrant(ctx context.Context, grant campaign.Grant) error {
	gs, err := s.groups(ctx)
	if err != nil {
		return err
	}
	r := roleRecord(grant)
	if have := gs.role(grant.Campaign, grant.Role); len(have) > 0 {
		var errs []error
		for _, g := range have {
			errs = append(errs, s.patch(ctx, g, r))
		}
		return errors.Join(errs...)
	}
	c, ok := gs.campaign(grant.Campaign)
	if !ok {
		return fmt.Errorf("campaign %q: %w", grant.Campaign, campaign.ErrNotFound)
	}
	return s.create(ctx, roleGroupName(grant.Campaign, grant.Role), c.pk, r)
}

// Members returns the members of campaign id's role groups, each with the
// role their group is for. It returns an error wrapping
// [campaign.ErrNotFound] if the campaign has no group.
func (s *Store) Members(ctx context.Context, id campaign.Id) ([]campaign.Member, error) {
	gs, err := s.groups(ctx)
	if err != nil {
		return nil, err
	}
	if _, ok := gs.campaign(id); !ok {
		return nil, fmt.Errorf("campaign %q: %w", id, campaign.ErrNotFound)
	}
	var members []campaign.Member
	seen := make(map[campaign.Member]bool)
	for _, g := range gs.roles(id) {
		users, err := s.users(ctx, g)
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			m := campaign.Member{User: u, Role: g.record.Role}
			// A duplicate role group would list its members twice.
			if !seen[m] {
				seen[m] = true
				members = append(members, m)
			}
		}
	}
	return members, nil
}

// AddMember adds user to the group for role r in campaign id. It returns an
// error wrapping [campaign.ErrNotFound] if there's no such group or user,
// and one wrapping [campaign.ErrInconsistent] if there's more than one group.
func (s *Store) AddMember(ctx context.Context, id campaign.Id, r campaign.Role, user campaign.UserId) error {
	pk, err := userPk(user)
	if err != nil {
		return err
	}
	gs, err := s.groups(ctx)
	if err != nil {
		return err
	}
	have := gs.role(id, r)
	if len(have) == 0 {
		return fmt.Errorf("campaign %q, role %q: %w", id, r, campaign.ErrNotFound)
	}
	if len(have) > 1 {
		return fmt.Errorf("campaign %q, role %q: %d groups: %w", id, r, len(have), campaign.ErrInconsistent)
	}
	g := have[0]
	resp, err := s.api.CoreAPI.CoreGroupsAddUserCreate(ctx, g.pk).
		UserAccountRequest(api.UserAccountRequest{Pk: pk}).Execute()
	if err != nil {
		return fmt.Errorf("adding user %q to group %q: %w", user, g.name, apiError(resp, err))
	}
	return nil
}

// RemoveMember takes user out of every group for role r in campaign id.
// Removing someone who isn't in one, or doesn't exist, changes nothing.
func (s *Store) RemoveMember(ctx context.Context, id campaign.Id, r campaign.Role, user campaign.UserId) error {
	pk, err := userPk(user)
	if err != nil {
		// No account has that Id, so nobody to remove.
		return nil
	}
	gs, err := s.groups(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, g := range gs.role(id, r) {
		resp, err := s.api.CoreAPI.CoreGroupsRemoveUserCreate(ctx, g.pk).
			UserAccountRequest(api.UserAccountRequest{Pk: pk}).Execute()
		err = apiError(resp, err)
		if err != nil && !errors.Is(err, campaign.ErrNotFound) {
			errs = append(errs, fmt.Errorf("removing user %q from group %q: %w", user, g.name, err))
		}
	}
	return errors.Join(errs...)
}

// User returns the account of the person who logs in as username, or an
// error wrapping [campaign.ErrNotFound]. Only internal and external users
// count, so nobody can give a service account a role.
func (s *Store) User(ctx context.Context, username string) (campaign.User, error) {
	people := []api.UserTypeEnum{api.USERTYPEENUM_INTERNAL, api.USERTYPEENUM_EXTERNAL}
	res, resp, err := s.api.CoreAPI.CoreUsersList(ctx).Username(username).Type_(people).Execute()
	if err != nil {
		return campaign.User{}, fmt.Errorf("looking up user %q: %w", username, apiError(resp, err))
	}
	if len(res.Results) == 0 {
		return campaign.User{}, fmt.Errorf("user %q: %w", username, campaign.ErrNotFound)
	}
	u := res.Results[0]
	return campaign.User{Id: userId(u.Pk), Username: u.Username, Name: u.Name}, nil
}

// Deactivate turns off user's authentik account, which makes authentik end
// its sessions and revoke its tokens. It returns an error wrapping
// [campaign.ErrNotFound] if there's no such account.
func (s *Store) Deactivate(ctx context.Context, user campaign.UserId) error {
	pk, err := userPk(user)
	if err != nil {
		return err
	}
	_, resp, err := s.api.CoreAPI.CoreUsersPartialUpdate(ctx, pk).
		PatchedUserRequest(api.PatchedUserRequest{IsActive: new(false)}).Execute()
	if err != nil {
		return fmt.Errorf("deactivating user %q: %w", user, apiError(resp, err))
	}
	return nil
}

// Check reports groups whose record can't be read, and people in a
// campaign's own group, where they hold no role.
func (s *Store) Check(ctx context.Context) error {
	gs, err := s.groups(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, g := range gs {
		if g.err != nil {
			errs = append(errs, fmt.Errorf("group %q: reading its record: %w: %w", g.name, g.err, campaign.ErrInconsistent))
			continue
		}
		if g.record.Kind != kindCampaign {
			continue
		}
		users, err := s.users(ctx, g)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(users) > 0 {
			errs = append(errs, fmt.Errorf("group %q: %d members of its own, who hold no role: %w",
				g.name, len(users), campaign.ErrInconsistent))
		}
	}
	return errors.Join(errs...)
}

// groups returns every group campaign-manager owns, without their members.
func (s *Store) groups(ctx context.Context) (groups, error) {
	var gs groups
	for page := int32(1); ; page++ {
		res, resp, err := s.api.CoreAPI.CoreGroupsList(ctx).
			IncludeUsers(false).PageSize(pageSize).Page(page).Execute()
		if err != nil {
			return nil, fmt.Errorf("listing groups: %w", apiError(resp, err))
		}
		for _, g := range res.Results {
			raw, ok := g.Attributes[recordKey]
			if !ok {
				continue
			}
			r, err := parseRecord(raw)
			gs = append(gs, group{pk: g.Pk, name: g.Name, attributes: g.Attributes, record: r, err: err})
		}
		if res.Pagination.Next == 0 {
			return gs, nil
		}
	}
}

// users returns g's members.
func (s *Store) users(ctx context.Context, g group) ([]campaign.User, error) {
	res, resp, err := s.api.CoreAPI.CoreGroupsRetrieve(ctx, g.pk).IncludeUsers(true).Execute()
	if err != nil {
		return nil, fmt.Errorf("listing the members of group %q: %w", g.name, apiError(resp, err))
	}
	users := make([]campaign.User, 0, len(res.UsersObj))
	for _, u := range res.UsersObj {
		users = append(users, campaign.User{Id: userId(u.Pk), Username: u.Username, Name: u.Name})
	}
	return users, nil
}

// baseGroup returns baseGroup's pk.
func (s *Store) baseGroup(ctx context.Context) (string, error) {
	res, resp, err := s.api.CoreAPI.CoreGroupsList(ctx).Name(baseGroup).IncludeUsers(false).Execute()
	if err != nil {
		return "", fmt.Errorf("finding the %q group: %w", baseGroup, apiError(resp, err))
	}
	if len(res.Results) != 1 {
		return "", fmt.Errorf("finding the %q group: %d found", baseGroup, len(res.Results))
	}
	return res.Results[0].Pk, nil
}

// create makes a group named name under parent, holding r. authentik's
// permission check lets campaign-manager set only a name, one parent and
// attributes when it creates a group.
func (s *Store) create(ctx context.Context, name, parent string, r record) error {
	_, resp, err := s.api.CoreAPI.CoreGroupsCreate(ctx).GroupRequest(api.GroupRequest{
		Name:       name,
		Parents:    []string{parent},
		Attributes: map[string]any{recordKey: r},
	}).Execute()
	if err != nil {
		return fmt.Errorf("creating group %q: %w", name, apiError(resp, err))
	}
	return nil
}

// patch writes r as g's record. authentik's permission check lets
// campaign-manager change only a group's name and attributes, with PATCH.
func (s *Store) patch(ctx context.Context, g group, r record) error {
	_, resp, err := s.api.CoreAPI.CoreGroupsPartialUpdate(ctx, g.pk).
		PatchedGroupRequest(api.PatchedGroupRequest{Attributes: g.withRecord(r)}).Execute()
	if err != nil {
		return fmt.Errorf("changing group %q: %w", g.name, apiError(resp, err))
	}
	return nil
}

func campaignGroupName(id campaign.Id) string {
	return baseGroup + "-" + string(id)
}

func roleGroupName(id campaign.Id, r campaign.Role) string {
	return campaignGroupName(id) + "-" + string(r)
}

func userId(pk int32) campaign.UserId {
	return campaign.UserId(strconv.FormatInt(int64(pk), 10))
}

// userPk returns the authentik pk a UserId stands for.
func userPk(id campaign.UserId) (int32, error) {
	n, err := strconv.ParseInt(string(id), 10, 32)
	if err != nil {
		return 0, fmt.Errorf("user %q: %w", id, campaign.ErrNotFound)
	}
	// ParseInt with bitSize 32 keeps n in int32's range.
	return int32(n), nil
}

// apiError adds what authentik said about a failed call to err, and wraps
// [campaign.ErrNotFound] if it answered 404.
func apiError(resp *http.Response, err error) error {
	if err == nil {
		return nil
	}
	if e, ok := errors.AsType[*api.GenericOpenAPIError](err); ok {
		if body := bytes.TrimSpace(e.Body()); len(body) > 0 {
			err = fmt.Errorf("%w: %s", err, body)
		}
	}
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %w", campaign.ErrNotFound, err)
	}
	return err
}
