package platformhttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/invites"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/users"
)

type invitationMail struct {
	enabled bool
	err     error
}

func (m invitationMail) Enabled() bool                            { return m.enabled }
func (m invitationMail) Send(context.Context, mail.Message) error { return m.err }

func TestInvitationSaysWhatHappenedToTheEmail(t *testing.T) {
	f := newMembershipHTTPFixture(t)
	for i, tt := range []struct {
		want   string
		sender invitationMail
	}{
		{"sent", invitationMail{enabled: true}},
		{"not_configured", invitationMail{}},
		{"failed", invitationMail{enabled: true, err: errors.New("connect SMTP: dial tcp 192.0.2.7:587: person@example.test refused")}},
	} {
		t.Run(tt.want, func(t *testing.T) {
			f := f
			f.handler = platformhttp.New(platformhttp.Deps{Version: "1.4.2", Store: f.data, Orgs: orgs.New(f.data), Authenticator: f.authenticator,
				Invites: invites.New(f.data, users.New(f.data), tt.sender, "https://supermetry.example")})
			path := fmt.Sprintf("/api/private/orgs/%d/invitations", f.orgID)
			email := fmt.Sprintf("person%d@example.test", i)
			w := f.request(http.MethodPost, path, "owner",
				fmt.Sprintf(`{"email":%q,"role":"viewer","site_ids":[]}`, email))
			var answer map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != http.StatusCreated {
				t.Fatalf("create status=%d, %v", w.Code, err)
			}
			link, _ := answer["link"].(string)
			if len(answer) != 3 || answer["email"] != tt.want || !strings.HasPrefix(link, "https://supermetry.example/invite?token=") {
				t.Fatalf("want only the id, link and email %s", tt.want)
			}
			w = f.request(http.MethodGet, path, "owner", "")
			var list struct {
				Data []struct {
					ID    int64  `json:"id"`
					Email string `json:"email"`
				} `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK {
				t.Fatalf("list status=%d, %v", w.Code, err)
			}
			var id int64
			for _, row := range list.Data {
				if row.Email == email {
					id = row.ID
				}
			}
			if id <= 0 || answer["id"] != float64(id) {
				t.Fatalf("created invitation id does not match list id %d", id)
			}
			preview := f.request(http.MethodGet, "/api/private/invitations/"+queryToken(t, link), "owner", "")
			if preview.Code != http.StatusOK {
				t.Errorf("the link does not work: status=%d body=%s", preview.Code, preview.Body)
			}
		})
	}
}
