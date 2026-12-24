package writer

import "crypto/sha256"

// ProfileTombstones is the process-local identity-erasure lookup used at the
// final persistence boundary. It must not perform database reads.
type ProfileTombstones interface {
	Contains(siteID int32, externalID string) bool
}

func (w *Writer) SetProfileTombstones(tombstones ProfileTombstones) {
	w.profileTombstones = tombstones
}

func (w *Writer) suppressTombstonedProfiles(events []Event) {
	if w.profileTombstones == nil {
		return
	}
	for index := range events {
		event := &events[index]
		if event.ProfileExternalID != "" && w.profileTombstones.Contains(event.SiteID, event.ProfileExternalID) {
			event.erase()
			event.ProfileExternalID = ""
			event.ProfileTraits = nil
			event.ProfileID = 0
		}
	}
}

// erase keeps the hash of the profile, in case the event is stored so late that the
// erasure does not find it.
func (e *Event) erase() {
	hash := sha256.Sum256([]byte(e.ProfileExternalID))
	e.erased = hash[:]
}
