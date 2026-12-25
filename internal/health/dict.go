package health

import "fmt"

var dimensionDictionaryKinds = [...]string{
	"path", "referrer", "source", "medium", "campaign", "utm_content",
	"utm_term", "event_name", "prop_key", "browser", "os", "region", "city",
	"browser_version", "os_version", "language", "hostname",
}

var dimensionDictionaryFill [len(dimensionDictionaryKinds)]Gauge

// SetDimensionDictionaryFill records the fraction of one dictionary kind's
// configured capacity that is currently cached.
func SetDimensionDictionaryFill(kind int, ratio float64) {
	if kind < 0 || kind >= len(dimensionDictionaryFill) {
		return
	}
	dimensionDictionaryFill[kind].Store(ratio)
}

// DictionaryFill is how full one kind of names is, from 0 to 1.
type DictionaryFill struct {
	Kind string
	Fill float64
}

// DimensionDictionaryFill returns the kinds that something writes. Names of
// properties have a kind too, but are stored with their events.
func DimensionDictionaryFill() []DictionaryFill {
	fills := make([]DictionaryFill, 0, len(dimensionDictionaryKinds))
	for kind, name := range dimensionDictionaryKinds {
		if name != "prop_key" {
			fills = append(fills, DictionaryFill{Kind: name, Fill: dimensionDictionaryFill[kind].Load()})
		}
	}
	return fills
}

func addDimensionDictionaryFill(snapshot map[string]float64) {
	for kind, name := range dimensionDictionaryKinds {
		snapshot[fmt.Sprintf(`dimension_dictionary_fill_ratio{kind=%q}`, name)] = dimensionDictionaryFill[kind].Load()
	}
}
