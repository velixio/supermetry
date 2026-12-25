package authz

import "testing"

// A member restricted to zero sites (e.g. after their sites were deleted) must
// see nothing, not everything: an empty restriction is not the nil "all sites".
func TestEmptySiteRestrictionGrantsNoSites(t *testing.T) {
	p := Principal{Role: RoleViewer, OrgID: 1, SiteIDs: []int32{}}
	if Can(p, ActionStatsRead, 1) {
		t.Fatal("empty site restriction granted access")
	}
	all := Principal{Role: RoleViewer, OrgID: 1}
	if !Can(all, ActionStatsRead, 1) {
		t.Fatal("nil site restriction must allow the org's sites")
	}
}

// The answer is about the right alone: which sites the principal can reach, even none,
// does not matter.
func TestCanOnGrantedSites(t *testing.T) {
	for name, test := range map[string]struct {
		p      Principal
		action Action
		want   bool
	}{
		"owner":                      {Principal{Role: RoleOwner, OrgID: 1}, ActionProfilesRead, true},
		"viewer":                     {Principal{Role: RoleViewer, OrgID: 1}, ActionProfilesRead, false},
		"viewer with the capability": {Principal{Role: RoleViewer, OrgID: 1, Capabilities: []string{"profiles.read"}}, ActionProfilesRead, true},
		"viewer of one site":         {Principal{Role: RoleViewer, OrgID: 1, SiteIDs: []int32{7}, Capabilities: []string{"profiles.read"}}, ActionProfilesRead, true},
		"viewer of no site":          {Principal{Role: RoleViewer, OrgID: 1, SiteIDs: []int32{}, Capabilities: []string{"profiles.read"}}, ActionProfilesRead, true},
		"viewer cannot edit goals":   {Principal{Role: RoleViewer, OrgID: 1}, ActionGoalsEdit, false},
		"key with the scope":         {Principal{Role: RoleKey, OrgID: 1, Scopes: []string{"profiles:read"}}, ActionProfilesRead, true},
		"key of one site":            {Principal{Role: RoleKey, OrgID: 1, SiteIDs: []int32{7}, Scopes: []string{"goals:write"}}, ActionGoalsEdit, true},
		"key without the scope":      {Principal{Role: RoleKey, OrgID: 1, Scopes: []string{"stats:read"}}, ActionProfilesRead, false},
		"share reads reports":        {Principal{Role: RoleShare, OrgID: 1, SiteIDs: []int32{7}}, ActionStatsRead, true},
		"share cannot read profiles": {Principal{Role: RoleShare, OrgID: 1, SiteIDs: []int32{7}}, ActionProfilesRead, false},
		"no organization":            {Principal{Role: RoleOwner}, ActionProfilesRead, false},
	} {
		sites := len(test.p.SiteIDs)
		if got := CanOnGrantedSites(test.p, test.action); got != test.want {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
		if len(test.p.SiteIDs) != sites {
			t.Errorf("%s: the sites of the principal changed", name)
		}
	}
}
