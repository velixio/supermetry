package closer

import (
	"slices"

	"supermetry/internal/dict"
	"supermetry/internal/privacy"
)

// RareVisitors is how many visitors a name needs in the retention period of a day to be kept
// with the totals of that day.
const RareVisitors = 5

// countedNames are the kinds that need RareVisitors for every name. A medium such as "email" says
// nothing about a visitor, and a page is an address that the website has.
var countedNames = []dict.Kind{dict.EventName, dict.Source, dict.Campaign, dict.UTMContent, dict.UTMTerm}

// countedNumbers are the kinds whose names with a long number are kept if RareVisitors used them, as
// the page of a product. Of every other kind a long number is always hidden. To keep, say, the
// numbers of ad campaigns under the same condition, add dict.Campaign here; nothing else has to change
// but the documentation.
var countedNumbers = []dict.Kind{dict.Path}

// NameRule is what decides whether the totals of a day keep a name.
type NameRule int

const (
	KeepName   NameRule = iota
	CountUsers          // keep it if RareVisitors used it
	HideName
)

// RuleFor is the one place that has the rules for names. The stored totals and the rollups follow it.
func RuleFor(kind dict.Kind, name string) NameRule {
	switch privacy.NamesPerson(name) {
	case privacy.EmailAddress:
		return HideName
	case privacy.LongNumber:
		if !slices.Contains(countedNumbers, kind) {
			return HideName
		}
		return CountUsers
	}
	if slices.Contains(countedNames, kind) {
		return CountUsers
	}
	return KeepName
}
