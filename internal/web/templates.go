package web

import (
	"embed"
	"fmt"
	"html/template"

	"github.com/pixil98/campaign-manager/internal/campaign"
)

//go:embed templates
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// The pages, by file name. Each fills in the layout.
const (
	layoutTemplate = "layout"
	pageCampaigns  = "campaigns.html"
	pageCampaign   = "campaign.html"
	pageError      = "error.html"
)

// parseTemplates returns each page parsed with the layout.
func parseTemplates() (map[string]*template.Template, error) {
	layout, err := template.ParseFS(templateFS, "templates/layout.html")
	if err != nil {
		return nil, fmt.Errorf("parsing the layout: %w", err)
	}
	pages := make(map[string]*template.Template)
	for _, name := range []string{pageCampaigns, pageCampaign, pageError} {
		t, err := layout.Clone()
		if err != nil {
			return nil, fmt.Errorf("copying the layout for %s: %w", name, err)
		}
		if _, err := t.ParseFS(templateFS, "templates/"+name); err != nil {
			return nil, fmt.Errorf("parsing %s: %w", name, err)
		}
		pages[name] = t
	}
	return pages, nil
}

// header is what every page's header shows.
type header struct {
	Username string
	Admin    bool
}

func headerFor(p person) header {
	return header{Username: p.username, Admin: p.caller.Admin}
}

type campaignsData struct {
	Header    header
	Campaigns []campaign.Campaign
}

type campaignData struct {
	Header   header
	Campaign campaign.Campaign
	Retired  bool
	// CanManage shows the members and the controls for them.
	CanManage   bool
	Members     []campaign.Member
	Roles       []campaign.Role
	DefaultRole campaign.Role
}

type errorData struct {
	Header  header
	Title   string
	Message string
}
