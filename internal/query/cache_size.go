package query

import "supermetry/internal/api"

const (
	// entryBytes is for the entry itself: its key, its place in the map and the
	// list, the response without its rows, and the notices in its meta part.
	entryBytes = 1024
	// stringBytes is for the string header; the text comes on top.
	stringBytes = 16
	// mapBytes and mapSlotBytes follow the maps of the Go runtime: a header, and
	// for each slot a string, an interface or number, and a control byte.
	mapBytes     = 48
	mapSlotBytes = 33
)

// responseBytes estimates how much memory a copy of the response takes. It counts
// every text in full, also one that several rows share, so it is rather too high.
func responseBytes(response api.QueryResponse) int {
	size := entryBytes + textsBytes(response.Columns) + textsBytes(response.Meta.SourcesUsed) +
		rowsBytes(response.Rows) + mapSize(len(response.Totals))
	if response.NextCursor != nil {
		size += len(*response.NextCursor)
	}
	if response.Comparison != nil {
		size += rowsBytes(response.Comparison.Rows) + mapSize(len(response.Comparison.Totals))
	}
	return size
}

func rowsBytes(rows []map[string]interface{}) int {
	size := 0
	for _, row := range rows {
		size += 8 + valueBytes(row)
	}
	return size
}

// valueBytes is what an interface value points to. The names of columns are not
// counted: they are constants of the program.
func valueBytes(value interface{}) int {
	switch typed := value.(type) {
	case nil:
		return 0
	case string:
		return stringBytes + len(typed)
	case map[string]interface{}:
		size := mapSize(len(typed))
		for _, nested := range typed {
			size += valueBytes(nested)
		}
		return size
	case []interface{}:
		size := 24 + 16*len(typed)
		for _, nested := range typed {
			size += valueBytes(nested)
		}
		return size
	case []string:
		return 24 + textsBytes(typed)
	default: // a number or a truth value
		return 8
	}
}

func textsBytes(texts []string) int {
	size := 0
	for _, text := range texts {
		size += stringBytes + len(text)
	}
	return size
}

// mapSize is the size of a map with so many entries. A map has 8 slots or, above
// that, a power of two of which at most seven eighths are used.
func mapSize(entries int) int {
	if entries == 0 {
		return mapBytes
	}
	slots := 8
	if entries > 8 {
		for slots*7/8 < entries {
			slots *= 2
		}
	}
	return mapBytes + slots*mapSlotBytes
}
