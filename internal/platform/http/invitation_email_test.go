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
			w := f.request(http.MethodPost, fmt.Sprintf("/api/private/orgs/%d/invitations", f.orgID), "owner",
				fmt.Sprintf(`{"email":"person%d@example.test","role":"viewer","site_ids":[]}`, i))
			var answer map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s, %v", w.Code, w.Body, err)
			}
			if len(answer) != 2 || answer["email"] != tt.want || !strings.HasPrefix(answer["link"], "https://supermetry.example/invite?token=") {
				t.Fatalf("answer = %v, want the link and email %s", answer, tt.want)
			}
			preview := f.request(http.MethodGet, "/api/private/invitations/"+queryToken(t, answer["link"]), "owner", "")
			if preview.Code != http.StatusOK {
				t.Errorf("the link does not work: status=%d body=%s", preview.Code, preview.Body)
			}
		})
	}
}
