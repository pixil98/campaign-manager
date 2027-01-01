package web

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"

	"github.com/pixil98/campaign-manager/internal/campaign"
)

// campaigns is what the site asks the campaign service to do.
type campaigns interface {
	Create(ctx context.Context, caller campaign.Caller, name string) (campaign.Campaign, error)
	Campaigns(ctx context.Context, caller campaign.Caller) ([]campaign.Campaign, error)
	Retire(ctx context.Context, caller campaign.Caller, id campaign.Id) error
	Members(ctx context.Context, caller campaign.Caller, id campaign.Id) ([]campaign.Member, error)
	User(ctx context.Context, caller campaign.Caller, username string) (campaign.User, error)
	SetRole(ctx context.Context, caller campaign.Caller, id campaign.Id, user campaign.UserId, r campaign.Role) error
	RemoveMember(ctx context.Context, caller campaign.Caller, id campaign.Id, user campaign.UserId) error
	Ban(ctx context.Context, caller campaign.Caller, user campaign.UserId) error
}

// authenticator logs people in and out, and says who a request is from.
// [*Login] is the real one.
type authenticator interface {
	begin(w http.ResponseWriter, r *http.Request)
	finish(w http.ResponseWriter, r *http.Request) error
	end(w http.ResponseWriter, r *http.Request) string
	identify(r *http.Request) (person, error)
}

// NewHandler returns campaign-manager's website. People log in through
// login, and the pages call svc. Problems that aren't the visitor's go to
// logger.
func NewHandler(svc campaigns, login *Login, logger *slog.Logger) (http.Handler, error) {
	if login == nil {
		return nil, errors.New("a login is required")
	}
	return newHandler(svc, login, logger)
}

func newHandler(svc campaigns, auth authenticator, logger *slog.Logger) (http.Handler, error) {
	if svc == nil {
		return nil, errors.New("a campaign service is required")
	}
	if logger == nil {
		return nil, errors.New("a logger is required")
	}
	pages, err := parseTemplates()
	if err != nil {
		return nil, err
	}
	s := &site{campaigns: svc, auth: auth, pages: pages, logger: logger}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.Handle("GET /static/", http.FileServerFS(staticFS))
	mux.HandleFunc("GET /login", auth.begin)
	mux.HandleFunc("GET /callback", s.callback)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /{$}", s.page(s.campaignList))
	mux.HandleFunc("POST /campaigns", s.page(s.create))
	mux.HandleFunc("GET /campaigns/{id}", s.page(s.campaignDetail))
	mux.HandleFunc("POST /campaigns/{id}/retire", s.page(s.retire))
	mux.HandleFunc("POST /campaigns/{id}/members", s.page(s.addMember))
	mux.HandleFunc("POST /campaigns/{id}/members/{user}/role", s.page(s.setRole))
	mux.HandleFunc("POST /campaigns/{id}/members/{user}/remove", s.page(s.removeMember))
	mux.HandleFunc("POST /campaigns/{id}/members/{user}/ban", s.page(s.ban))
	return withHeaders(http.NewCrossOriginProtection().Handler(mux)), nil
}

type site struct {
	campaigns campaigns
	auth      authenticator
	pages     map[string]*template.Template
	logger    *slog.Logger
}

// pageFunc answers a request from p. An error it returns is shown as an
// error page.
type pageFunc func(w http.ResponseWriter, r *http.Request, p person) error

// page makes page a handler for logged-in people. Anyone else is sent to log
// in, or refused if they were sending a form.
func (s *site) page(page pageFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.auth.identify(r)
		if err != nil {
			if r.Method == http.MethodGet {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			s.render(w, r, http.StatusUnauthorized, pageError, errorData{
				Title: "Logged out", Message: "You're not logged in any more. Log in and try again.",
			})
			return
		}
		if err := page(w, r, p); err != nil {
			s.fail(w, r, p, err)
		}
	}
}

func (s *site) callback(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.finish(w, r); err != nil {
		s.logger.InfoContext(r.Context(), "a login failed", "error", err)
		s.render(w, r, http.StatusBadRequest, pageError, errorData{
			Title: "Login didn't work", Message: "Logging in didn't work. Try again.",
		})
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *site) logout(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, s.auth.end(w, r), http.StatusSeeOther)
}

func (s *site) campaignList(w http.ResponseWriter, r *http.Request, p person) error {
	list, err := s.campaigns.Campaigns(r.Context(), p.caller)
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, pageCampaigns, campaignsData{Header: headerFor(p), Campaigns: list})
	return nil
}

func (s *site) create(w http.ResponseWriter, r *http.Request, p person) error {
	c, err := s.campaigns.Create(r.Context(), p.caller, r.FormValue("name"))
	if err != nil {
		return err
	}
	http.Redirect(w, r, campaignPath(c.Id), http.StatusSeeOther)
	return nil
}

func (s *site) campaignDetail(w http.ResponseWriter, r *http.Request, p person) error {
	id := campaign.Id(r.PathValue("id"))
	list, err := s.campaigns.Campaigns(r.Context(), p.caller)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(c campaign.Campaign) bool { return c.Id == id })
	if i < 0 {
		return campaign.ErrNotFound
	}
	data := campaignData{
		Header:      headerFor(p),
		Campaign:    list[i],
		Retired:     list[i].State != campaign.StateActive,
		CanManage:   p.caller.CanManage(id),
		Roles:       campaign.Roles(),
		DefaultRole: campaign.RoleMember,
	}
	if data.CanManage {
		data.Members, err = s.campaigns.Members(r.Context(), p.caller, id)
		if err != nil {
			return err
		}
		slices.SortFunc(data.Members, func(a, b campaign.Member) int {
			return cmp.Or(cmp.Compare(a.User.Username, b.User.Username), cmp.Compare(a.Role, b.Role))
		})
	}
	s.render(w, r, http.StatusOK, pageCampaign, data)
	return nil
}

func (s *site) retire(w http.ResponseWriter, r *http.Request, p person) error {
	id := campaign.Id(r.PathValue("id"))
	if err := s.campaigns.Retire(r.Context(), p.caller, id); err != nil {
		return err
	}
	http.Redirect(w, r, campaignPath(id), http.StatusSeeOther)
	return nil
}

func (s *site) addMember(w http.ResponseWriter, r *http.Request, p person) error {
	id := campaign.Id(r.PathValue("id"))
	u, err := s.campaigns.User(r.Context(), p.caller, r.FormValue("username"))
	if err != nil {
		return err
	}
	if err := s.campaigns.SetRole(r.Context(), p.caller, id, u.Id, campaign.Role(r.FormValue("role"))); err != nil {
		return err
	}
	http.Redirect(w, r, campaignPath(id), http.StatusSeeOther)
	return nil
}

func (s *site) setRole(w http.ResponseWriter, r *http.Request, p person) error {
	id, user := campaign.Id(r.PathValue("id")), campaign.UserId(r.PathValue("user"))
	if err := s.campaigns.SetRole(r.Context(), p.caller, id, user, campaign.Role(r.FormValue("role"))); err != nil {
		return err
	}
	http.Redirect(w, r, campaignPath(id), http.StatusSeeOther)
	return nil
}

func (s *site) removeMember(w http.ResponseWriter, r *http.Request, p person) error {
	id, user := campaign.Id(r.PathValue("id")), campaign.UserId(r.PathValue("user"))
	if err := s.campaigns.RemoveMember(r.Context(), p.caller, id, user); err != nil {
		return err
	}
	http.Redirect(w, r, campaignPath(id), http.StatusSeeOther)
	return nil
}

func (s *site) ban(w http.ResponseWriter, r *http.Request, p person) error {
	id, user := campaign.Id(r.PathValue("id")), campaign.UserId(r.PathValue("user"))
	if err := s.campaigns.Ban(r.Context(), p.caller, user); err != nil {
		return err
	}
	http.Redirect(w, r, campaignPath(id), http.StatusSeeOther)
	return nil
}

// fail shows err as an error page. Problems that aren't the visitor's are
// logged, and only said to have happened.
func (s *site) fail(w http.ResponseWriter, r *http.Request, p person, err error) {
	data := errorData{Header: headerFor(p), Title: "Something went wrong", Message: err.Error()}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, campaign.ErrForbidden):
		status, data.Title, data.Message = http.StatusForbidden, "Not allowed", "You don't have permission to do that."
	case errors.Is(err, campaign.ErrNotFound):
		status, data.Title = http.StatusNotFound, "Not found"
	case errors.Is(err, campaign.ErrInvalid):
		status, data.Title = http.StatusBadRequest, "That didn't work"
	case errors.Is(err, campaign.ErrRetired):
		status, data.Title = http.StatusConflict, "Campaign retired"
		data.Message = "The campaign is retired, so its members can't change."
	default:
		s.logger.ErrorContext(r.Context(), "a request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		data.Message = "Something went wrong on our side. It's been logged."
	}
	s.render(w, r, status, pageError, data)
}

// render writes page with data, or a plain error if it doesn't render.
func (s *site) render(w http.ResponseWriter, r *http.Request, status int, page string, data any) {
	var buf bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&buf, layoutTemplate, data); err != nil {
		s.logger.ErrorContext(r.Context(), "rendering a page", "page", page, "error", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func campaignPath(id campaign.Id) string {
	return "/campaigns/" + url.PathEscape(string(id))
}

// withHeaders adds headers that keep the site's pages out of frames and
// caches, and stop them loading anything from elsewhere.
func withHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
