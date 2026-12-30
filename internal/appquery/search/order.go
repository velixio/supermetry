package search

// IssueOrder returns only trusted SQL fragments. Last activity and the stable
// issue ID break ties before pagination.
func IssueOrder(sort string) (string, bool) {
	switch sort {
	case "", "last_seen":
		return "a.last_seen desc, i.id desc", true
	case "last_seen_asc":
		return "a.last_seen asc, i.id asc", true
	case "first_seen":
		return "a.first_seen desc, a.last_seen desc, i.id desc", true
	case "first_seen_asc":
		return "a.first_seen asc, a.last_seen desc, i.id desc", true
	case "events":
		return "a.events desc, a.last_seen desc, i.id desc", true
	case "events_asc":
		return "a.events asc, a.last_seen desc, i.id desc", true
	case "users":
		return "a.users desc, a.last_seen desc, i.id desc", true
	case "users_asc":
		return "a.users asc, a.last_seen desc, i.id desc", true
	default:
		return "", false
	}
}
