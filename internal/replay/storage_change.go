package replay

import "cmp"

// StorageChange returns what the audit log says of a save of the storage settings, or nil if
// nothing changed. It names the kind and the place before and after, but never a key. moves:
// the save has stored a new request to move the files.
func StorageChange(before, after StoredStorage, resolve func(StoredStorage) StorageSettings, moves bool) map[string]any {
	from, to := resolve(before), resolve(after)
	keys := before.S3.AccessKey != after.S3.AccessKey || before.S3.SecretKey != after.S3.SecretKey
	place := from.Backend.V != to.Backend.V || placeText(from) != placeText(to)
	// The region, or settings of the kind that is not in use.
	before.S3.AccessKey, before.S3.SecretKey, after.S3.AccessKey, after.S3.SecretKey = "", "", "", ""
	before.Backend, after.Backend = cmp.Or(before.Backend, "disk"), cmp.Or(after.Backend, "disk")
	other := !place && before != after
	if !keys && !place && !other && !moves {
		return nil
	}
	return map[string]any{
		"backend_before": from.Backend.V, "place_before": placeText(from),
		"backend": to.Backend.V, "place": placeText(to),
		"keys_changed": keys, "other_settings_changed": other, "files_move": moves,
	}
}
